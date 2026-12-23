#!/usr/bin/env bash
# Shows on a real tenant what happens when someone adds a workspace Admin by
# hand, first with the official role assignment resource and then with
# fabricguard_workspace_access.
#
# Creates two workspaces named ws-guard-proof-*, without a capacity, and deletes
# them at the end. Needs terraform, az (signed in), go and jq.
#
#   FABRIC_TENANT_ID     tenant to use; must match the signed in az account
#   FABRICGUARD_GROUP_A  object ID of a group that keeps the Contributor role
#   FABRICGUARD_GROUP_B  object ID of a group added by hand as Admin
#
# Output goes to the terminal and, with IDs replaced, to evidence/drift-proof.txt.
set -euo pipefail

: "${FABRIC_TENANT_ID:?}" "${FABRICGUARD_GROUP_A:?}" "${FABRICGUARD_GROUP_B:?}"
export FABRIC_USE_CLI=true CHECKPOINT_DISABLE=1 TF_IN_AUTOMATION=1 TF_INPUT=0

root=$(cd "$(dirname "$0")/.." && pwd)
api=https://api.fabric.microsoft.com
version=0.1.0

signed_in=$(az account show --query tenantId -o tsv)
if [ "$signed_in" != "$FABRIC_TENANT_ID" ]; then
  echo "az is signed in to another tenant. Sign in, or set AZURE_CONFIG_DIR." >&2
  exit 1
fi
caller=$(az ad signed-in-user show --query id -o tsv)

work=$(mktemp -d)
raw=$work/output.log
workspaces=()

cleanup() {
  status=$?
  for dir in "$work/official" "$work/guard"; do
    if [ -f "$dir/terraform.tfstate" ]; then
      terraform -chdir="$dir" destroy -auto-approve -no-color >/dev/null 2>&1 ||
        echo "destroy failed in $dir, delete the ws-guard-proof-* workspaces by hand" >&2
    fi
  done
  exit "$status"
}
trap cleanup EXIT

say() { printf '\n## %s\n' "$*" | tee -a "$raw"; }

# run prints a command's output and its exit code, and fails on an unexpected one.
run() {
  local want=$1 start=$SECONDS rc=0
  shift
  "$@" >"$work/last.log" 2>&1 || rc=$?
  cat "$work/last.log" | tee -a "$raw"
  printf '[exit %s, expected %s, %ss]\n' "$rc" "$want" $((SECONDS - start)) | tee -a "$raw"
  [ "$rc" = "$want" ]
}

roles() {
  az rest --method get --url "$api/v1/workspaces/$1/roleAssignments" --resource "$api" |
    jq -r '.value[] | "  \(.role)\t\(.principal.type)\t\(.principal.id)"' | sort | tee -a "$raw"
}

add_admin_by_hand() {
  az rest --method post --url "$api/v1/workspaces/$1/roleAssignments" --resource "$api" \
    --body "{\"principal\":{\"id\":\"$FABRICGUARD_GROUP_B\",\"type\":\"Group\"},\"role\":\"Admin\"}" >/dev/null
  echo "added group B as Admin with the REST API" | tee -a "$raw"
}

# Build this checkout and serve it to Terraform from a local mirror.
platform=$(go env GOOS)_$(go env GOARCH)
mirror=$work/mirror/registry.terraform.io/gustcol/fabricguard/$version/$platform
mkdir -p "$mirror" "$work/official" "$work/guard"
(cd "$root" && go build -o "$mirror/terraform-provider-fabricguard_v$version" .)
cat >"$work/terraformrc" <<RC
provider_installation {
  filesystem_mirror {
    path    = "$work/mirror"
    include = ["registry.terraform.io/gustcol/fabricguard"]
  }
  direct {
    exclude = ["registry.terraform.io/gustcol/fabricguard"]
  }
}
RC
export TF_CLI_CONFIG_FILE=$work/terraformrc

stamp=$(date +%s)
cat >"$work/official/main.tf" <<TF
terraform {
  required_providers {
    fabric = { source = "microsoft/fabric", version = "1.16.0" }
  }
}

resource "fabric_workspace" "this" {
  display_name = "ws-guard-proof-official-$stamp"
}

resource "fabric_workspace_role_assignment" "engineers" {
  workspace_id = fabric_workspace.this.id
  principal    = { id = "$FABRICGUARD_GROUP_A", type = "Group" }
  role         = "Contributor"
}

output "workspace_id" { value = fabric_workspace.this.id }
TF

cat >"$work/guard/main.tf" <<TF
terraform {
  required_providers {
    fabric      = { source = "microsoft/fabric", version = "1.16.0" }
    fabricguard = { source = "gustcol/fabricguard", version = "$version" }
  }
}

resource "fabric_workspace" "this" {
  display_name = "ws-guard-proof-$stamp"
}

resource "fabricguard_workspace_access" "this" {
  workspace_id = fabric_workspace.this.id
  access = [
    { principal_id = "$caller", principal_type = "User", role = "Admin" },
    { principal_id = "$FABRICGUARD_GROUP_A", principal_type = "Group", role = "Contributor" },
  ]
}

output "workspace_id" { value = fabric_workspace.this.id }
TF

echo "Drift proof, $(date -u +%Y-%m-%dT%H:%MZ), $(terraform version | head -1)" | tee "$raw"

for name in official guard; do
  terraform -chdir="$work/$name" init -no-color >"$work/$name/init.log" 2>&1 || { cat "$work/$name/init.log" >&2; exit 1; }
done

say "Official resource only: apply"
run 0 terraform -chdir="$work/official" apply -auto-approve -no-color
id=$(terraform -chdir="$work/official" output -raw workspace_id)
workspaces+=("$id")
say "Official resource only: add an Admin by hand"
add_admin_by_hand "$id"
roles "$id"
say "Official resource only: plan (exit 0 means Terraform sees no change)"
run 0 terraform -chdir="$work/official" plan -detailed-exitcode -no-color

say "fabricguard_workspace_access: apply"
run 0 terraform -chdir="$work/guard" apply -auto-approve -no-color
id=$(terraform -chdir="$work/guard" output -raw workspace_id)
workspaces+=("$id")
say "plan right after apply"
run 0 terraform -chdir="$work/guard" plan -detailed-exitcode -no-color
say "add an Admin by hand"
add_admin_by_hand "$id"
roles "$id"
say "plan (exit 2 means drift was found)"
run 2 terraform -chdir="$work/guard" plan -detailed-exitcode -no-color
say "apply"
run 0 terraform -chdir="$work/guard" apply -auto-approve -no-color
say "plan after apply"
run 0 terraform -chdir="$work/guard" plan -detailed-exitcode -no-color
say "roles in Fabric now"
roles "$id"

# Replace real IDs before anything is kept.
out=$root/evidence/drift-proof.txt
args=(-e "s/$FABRIC_TENANT_ID/<tenant-id>/g" -e "s/$caller/<caller-object-id>/g"
  -e "s/$FABRICGUARD_GROUP_A/<group-a>/g" -e "s/$FABRICGUARD_GROUP_B/<group-b>/g")
for i in "${!workspaces[@]}"; do
  args+=(-e "s/${workspaces[$i]}/<workspace-$((i + 1))-id>/g")
done
sed "${args[@]}" \
  -E -e 's/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/<id>/g' \
  "$raw" >"$out"
echo
echo "wrote $out"
