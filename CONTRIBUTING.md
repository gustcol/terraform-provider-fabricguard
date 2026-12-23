# Contributing

## Build and test

You need Go (the version in `go.mod`) and Terraform.

```sh
go build ./...
go test ./...        # uses a local fake of the Fabric API, no tenant needed
go vet ./...
go generate ./...    # rebuilds docs/ from the schema, examples/ and templates/
```

CI also runs `staticcheck` and `govulncheck`, and fails when `docs/` is out of date.

Safety rules of the access resource live in `internal/access`. A change there needs a test that fails without it.

## Trying a local build

Put the binary in a local mirror and point Terraform at it:

```sh
platform=$(go env GOOS)_$(go env GOARCH)
dir=$HOME/.terraform.d/fabricguard-mirror/registry.terraform.io/gustcol/fabricguard/0.1.0/$platform
mkdir -p "$dir" && go build -o "$dir/terraform-provider-fabricguard_v0.1.0" .
```

```hcl
# dev.tfrc, used with TF_CLI_CONFIG_FILE=dev.tfrc
provider_installation {
  filesystem_mirror {
    path    = "/home/you/.terraform.d/fabricguard-mirror"
    include = ["registry.terraform.io/gustcol/fabricguard"]
  }
  direct {
    exclude = ["registry.terraform.io/gustcol/fabricguard"]
  }
}
```

## Acceptance tests

They use a real tenant. Use a lab tenant, never one that matters. They create and delete workspaces named
`ws-guard-acc-*` without a capacity, give two existing groups roles in them, and read workspaces and tenant settings
through the admin API. They change nothing else. The signed in account needs to be a Fabric administrator.

```sh
export FABRIC_TENANT_ID=00000000-0000-0000-0000-000000000000
export FABRIC_USE_CLI=true
export FABRICGUARD_ACC_GROUP_A=<object ID of a lab group>
export FABRICGUARD_ACC_GROUP_B=<object ID of another lab group>
TF_ACC=1 go test ./internal/provider/ -run TestAcc -v -timeout 30m
```

If a test is interrupted, delete the leftover `ws-guard-acc-*` workspaces by hand.

## Releasing

1. Update `CHANGELOG.md`.
2. Push a tag like `v0.1.0`. The release workflow builds, signs and publishes the GitHub release, and the Terraform
   Registry picks it up.
