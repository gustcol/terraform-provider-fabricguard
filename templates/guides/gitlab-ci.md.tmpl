---
page_title: "GitLab CI without stored passwords"
description: |-
  Sign in from GitLab CI with an OIDC ID token, so that no client secret is stored.
---

# GitLab CI without stored passwords

GitLab can give each job a signed ID token. Microsoft Entra ID can trust that token for one app registration, so the
pipeline needs no client secret. Both `microsoft/fabric` and `fabricguard` accept it through `FABRIC_OIDC_TOKEN`.

## 1. App registration

Create an app registration and its service principal, then note the tenant ID, the client ID and the **object ID of
the service principal**. Workspace roles use the object ID, not the client ID.

```sh
az ad app create --display-name fabric-terraform
az ad sp create --id <client-id>
az ad sp show --id <client-id> --query id -o tsv   # object ID for workspace roles
```

## 2. Federated credential

The `issuer` is your GitLab URL. The `subject` must match the `sub` claim of the job token, which by default is
`project_path:{group}/{project}:ref_type:{type}:ref:{branch}`. Entra ID compares it exactly.

```json
{
  "name": "gitlab-main",
  "issuer": "https://gitlab.example.com",
  "subject": "project_path:data/fabric-platform:ref_type:branch:ref:main",
  "audiences": ["api://AzureADTokenExchange"]
}
```

```sh
az ad app federated-credential create --id <client-id> --parameters credential.json
```

Entra ID must be able to reach the issuer URL over the internet. A protected branch keeps others from running jobs
that match this subject.

## 3. Fabric permissions

A Fabric administrator has to allow the service principal in the tenant settings, preferably through a security group:

| Need | Tenant setting |
|---|---|
| Any use of the Fabric API | Service principals can call Fabric public APIs |
| Creating workspaces | Service principals can create workspaces, connections, and deployment pipelines |
| The two data sources | Service principals can access read-only admin APIs |

For a workspace that already exists, give the service principal the Admin role in it first. A workspace that the
pipeline creates has it as Admin from the start.

## 4. Pipeline

Set `FABRIC_TENANT_ID` and `FABRIC_CLIENT_ID` as CI/CD variables. They are not secrets.

```yaml
default:
  image:
    name: hashicorp/terraform:1.14
    entrypoint: [""]

variables:
  FABRIC_USE_OIDC: "true"

.fabric:
  id_tokens:
    FABRIC_OIDC_TOKEN:
      aud: api://AzureADTokenExchange
  before_script:
    - terraform init -input=false

plan:
  extends: .fabric
  stage: test
  script:
    - terraform plan -input=false -out=plan.tfplan
  artifacts:
    paths: [plan.tfplan]
    access: developer
    expire_in: 1 day
  rules:
    - if: $CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH

apply:
  extends: .fabric
  stage: deploy
  script:
    - terraform apply -input=false plan.tfplan
  rules:
    - if: $CI_COMMIT_BRANCH == $CI_DEFAULT_BRANCH
      when: manual
```

Keep the state somewhere shared before using this, for example
[GitLab-managed Terraform state](https://docs.gitlab.com/user/infrastructure/iac/terraform_state/). A plan file can
contain sensitive values, so limit who can download it.

## Drift on a schedule

A scheduled pipeline that runs `terraform plan -detailed-exitcode` fails with exit code 2 when the access list in a
workspace differs from the configuration, for example after someone added an Admin by hand.

```yaml
drift:
  extends: .fabric
  stage: test
  script:
    - terraform plan -input=false -detailed-exitcode
  rules:
    - if: $CI_PIPELINE_SOURCE == "schedule"
```

## References

- [GitLab: OpenID Connect with Azure](https://docs.gitlab.com/ci/cloud_services/azure/)
- [GitLab: ID tokens](https://docs.gitlab.com/ci/secrets/id_token_authentication/)
- [Microsoft: configure an app to trust an external identity provider](https://learn.microsoft.com/en-us/entra/workload-id/workload-identity-federation-create-trust)
