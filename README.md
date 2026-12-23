# terraform-provider-fabricguard

Guard rails for Microsoft Fabric, to use next to the official
[`microsoft/fabric`](https://registry.terraform.io/providers/microsoft/fabric/latest) provider.

This is an independent project. It is not made, endorsed or supported by Microsoft. Microsoft, Microsoft Fabric,
Microsoft Entra and Power BI are trademarks of Microsoft.

## Why

The official provider manages workspace access one assignment at a time, with `fabric_workspace_role_assignment`.
Assignments it does not know about are not its business. If someone adds an extra Admin to the workspace by hand,
`terraform plan` says there is nothing to do.

`fabricguard_workspace_access` manages the whole list. The extra Admin shows in `plan` and is removed on `apply`.

Both behaviors, on a real tenant with microsoft/fabric 1.16.0 (from [evidence/drift-proof.txt](evidence/drift-proof.txt),
produced by [scripts/drift-proof.sh](scripts/drift-proof.sh)):

```text
## Official resource only: plan (exit 0 means Terraform sees no change)
No changes. Your infrastructure matches the configuration.

## plan (exit 2 means drift was found)
  ~ resource "fabricguard_workspace_access" "this" {
      ~ access             = [
          - {
              - principal_id   = "<group-b>" -> null
              - principal_type = "Group" -> null
              - role           = "Admin" -> null
            },
            # (2 unchanged elements hidden)
        ]
    }
Plan: 0 to add, 1 to change, 0 to destroy.
```

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/drift-proof-dark.svg">
  <img src="assets/drift-proof-light.svg" alt="An Admin added outside Terraform: the official resource plans no changes, fabricguard removes it">
</picture>

## What is in it

| Name | What it does |
|---|---|
| [`fabricguard_workspace_access`](docs/resources/workspace_access.md) (resource) | The complete list of who has a role in one workspace. |
| [`fabricguard_access_review`](docs/data-sources/access_review.md) (data source) | Workspaces of the tenant with their access, and findings: roles given to people, too many admins, no admin group. |
| [`fabricguard_tenant_posture`](docs/data-sources/tenant_posture.md) (data source) | Risky tenant settings that are on for the whole organization. |

## Compared with the official provider

| | `microsoft/fabric` 1.16.0 | `fabricguard` |
|---|---|---|
| Scope | Fabric items, workspaces, capacities, tenant settings and more | Three things around access and settings |
| Workspace roles | `fabric_workspace_role_assignment`, one assignment each | `fabricguard_workspace_access`, the full list |
| A role added outside Terraform | Not shown in `plan` | Shown in `plan`, removed on `apply` |
| Seeing all roles of a workspace | `fabric_workspace_role_assignments` data source, one workspace | Same through the resource; tenant wide through `fabricguard_access_review` |
| Tenant settings | Reads all of them; `fabric_tenant_setting` changes them | Reads and reports a short list of risky ones. Changes nothing |

Use the official provider for everything else. You could write your own `check` block on top of its data source to
detect extra assignments, but nothing would remove them.

Do not use `fabric_workspace_role_assignment` and `fabricguard_workspace_access` on the same workspace. Each would undo
the other.

## Quick start

**Not in the Terraform Registry yet.** Until it is, `terraform init` cannot find it. Download the zip for your system from
[Releases](https://github.com/gustcol/terraform-provider-fabricguard/releases) and use a
[filesystem mirror](https://developer.hashicorp.com/terraform/cli/config/config-file#explicit-installation-method-configuration).

You need Terraform 1.8 or later, a Fabric workspace or the right to create one, and the Admin role on it.
Sign in with `az login`, then:

```hcl
terraform {
  required_providers {
    fabric      = { source = "microsoft/fabric", version = "~> 1.16" }
    fabricguard = { source = "gustcol/fabricguard", version = "~> 0.1" }
  }
}

provider "fabric" {}
provider "fabricguard" {}

resource "fabric_workspace" "sales" {
  display_name = "sales-dev"
}

resource "fabricguard_workspace_access" "sales" {
  workspace_id = fabric_workspace.sales.id

  access = [
    # You. The workspace creator is already Admin, so keep yourself on the list.
    { principal_id = var.my_object_id, principal_type = "User", role = "Admin" },
    { principal_id = var.engineer_group_id, principal_type = "Group", role = "Contributor" },
  ]
}

variable "my_object_id" { type = string }
variable "engineer_group_id" { type = string }
```

```sh
export TF_VAR_my_object_id=$(az ad signed-in-user show --query id -o tsv)
export TF_VAR_engineer_group_id=$(az ad group show --group <group name> --query id -o tsv)
terraform init && terraform apply
```

In a pipeline, sign in with OIDC instead. See the [GitLab CI guide](docs/guides/gitlab-ci.md).

## Safety rules of the access resource

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/safety-checks-dark.svg">
  <img src="assets/safety-checks-light.svg" alt="Checks made before workspace access is changed">
</picture>

- The configuration must have at least one Admin, and each principal appears once.
- Apply adds and changes roles before it removes any, with new Admins first. It stops at the first error, so a failed
  addition is never followed by a removal.
- It never removes or demotes the last Admin.
- It refuses to remove or demote the identity running Terraform, unless `allow_self_removal = true`. That identity is
  the `oid` claim of the access token.
- After a failed apply, state holds the access list as it is in Fabric.
- `terraform destroy` changes nothing in Fabric by default. With `on_destroy = "remove"` it removes everything except
  the Admins.
- `only_groups = true` refuses roles for users.

**On the first apply to a workspace that already has access, the plan diff shows only your list.** The plan also prints
a warning that names what will be removed or demoted. Read it. When the workspace is created in the same run its ID is
not known yet, and there is nothing to warn about.

## Limits

- **Access through a group.** The self-removal check only sees direct assignments. If your Admin role comes from a
  group and the change takes that group's role away, you get a warning, not a refusal, because the provider cannot
  read group membership. An empty or wrong group as the only Admin can also lock everyone out. A Fabric administrator
  can then [restore access in the admin portal](https://learn.microsoft.com/en-us/fabric/admin/portal-workspaces#manage-workspace-access).
- **Only workspace roles.** Item permissions, sharing links, OneLake data access roles, app audiences and domain or
  tenant administrators can all give access too. This resource does not see them.
- **Drift is found when Terraform runs.** Run `plan -detailed-exitcode` on a schedule. Between runs, a change made by
  hand stays.
- **Changes between plan and apply.** Apply reads the list again. If someone gets a role after the plan was made, and the
  plan has any change for that workspace, apply removes that role too, even though the plan did not show it.
- **Blocked connections.** If a firewall or proxy silently drops the connection, a run can wait several minutes before it
  fails with `i/o timeout`.
- **Concurrent changes.** Two configurations managing the same workspace will undo each other. A person changing roles
  during an apply can make it fail; run it again.
- **Admin API rate limit.** Listing workspaces and reading their access allow 200 requests an hour each. The access
  review makes one request per workspace, in plan and again in apply, so it stops at `max_workspaces` (100 by default)
  and does not fit very large tenants without `name_regex`.
- **The posture baseline is an opinion.** It is not a Microsoft or CIS benchmark, and setting names can change. Check
  `missing_settings`.
- **Sign-in methods.** Azure CLI, client secret and OIDC token. Public cloud only.
- **Tested with** Terraform 1.14.9 and microsoft/fabric 1.16.0, signed in as a user through the Azure CLI. Sign-in with a
  client secret or an OIDC token, and service principal callers, have not been tried against a tenant. Only the
  handling of their settings has unit tests. Paging, throttling and long running answers are tested against a local
  fake.

## What it does not do

It does not create workspaces or items, change tenant settings, manage groups or users, or read activity logs. It does
not store user names or email addresses in state, only object IDs.

## Development

See [CONTRIBUTING.md](CONTRIBUTING.md). Security reports: [SECURITY.md](SECURITY.md).

## License

[Apache License 2.0](LICENSE).
