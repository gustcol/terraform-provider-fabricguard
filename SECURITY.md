# Security

## Reporting a problem

Report suspected vulnerabilities privately with **Report a vulnerability** on the Security tab of this repository.
Do not open a public issue. Include the provider version, what you did and what happened, with tokens, tenant IDs and
names removed.

This is a volunteer project with no response time guarantee. Fixes go into the latest release only.

## What the provider handles

- It gets Microsoft Entra tokens through the Azure SDK and sends them only to `https://api.fabric.microsoft.com`.
  It does not follow redirects, and no setting of the provider changes the endpoint. For client secret and OIDC
  sign-in the authority is fixed to the Microsoft Entra public cloud. With the Azure CLI, the CLI's own settings apply.
- It does not log tokens, request bodies or response bodies. Debug logs contain request paths, which include workspace
  IDs.
- State contains workspace IDs and names, principal object IDs and roles, and tenant setting names and titles. It does
  not contain user names, email addresses or tokens. Treat state as sensitive anyway.
- `client_secret` and `oidc_token` are marked sensitive. Prefer environment variables to values in configuration.

## Verifying a release

Releases include a `SHA256SUMS` file signed with GPG. The Terraform Registry checks the signature when it installs the
provider.
