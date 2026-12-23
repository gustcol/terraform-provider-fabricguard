package provider

import (
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/types"
)

func TestReadAuth(t *testing.T) {
	for name, tc := range map[string]struct {
		env     map[string]string
		model   providerModel
		problem string
		check   func(authSettings) bool
	}{
		"nothing set": {check: func(a authSettings) bool { return !a.useOIDC && a.clientSecret == "" }},
		"cli": {
			env:   map[string]string{"FABRIC_USE_CLI": "true", "FABRIC_TENANT_ID": "t"},
			check: func(a authSettings) bool { return a.useCLI && a.tenantID == "t" },
		},
		"oidc": {
			env:   map[string]string{"FABRIC_USE_OIDC": "true", "FABRIC_TENANT_ID": "t", "FABRIC_CLIENT_ID": "c", "FABRIC_OIDC_TOKEN": "x"},
			check: func(a authSettings) bool { return a.useOIDC && a.oidcToken == "x" },
		},
		"oidc without token": {
			env:     map[string]string{"FABRIC_USE_OIDC": "true", "FABRIC_TENANT_ID": "t", "FABRIC_CLIENT_ID": "c"},
			problem: "OIDC needs",
		},
		"oidc and secret": {
			env:     map[string]string{"FABRIC_USE_OIDC": "true", "FABRIC_TENANT_ID": "t", "FABRIC_CLIENT_ID": "c", "FABRIC_OIDC_TOKEN": "x", "FABRIC_CLIENT_SECRET": "s"},
			problem: "remove the client secret",
		},
		"secret without tenant": {
			env:     map[string]string{"FABRIC_CLIENT_SECRET": "s", "FABRIC_CLIENT_ID": "c"},
			problem: "needs tenant_id",
		},
		"configuration wins": {
			env:   map[string]string{"FABRIC_TENANT_ID": "env"},
			model: providerModel{TenantID: types.StringValue("hcl")},
			check: func(a authSettings) bool { return a.tenantID == "hcl" },
		},
		"both methods": {
			env:     map[string]string{"FABRIC_USE_OIDC": "true", "FABRIC_USE_CLI": "true"},
			problem: "cannot both be true",
		},
		"bad bool":          {env: map[string]string{"FABRIC_USE_CLI": "yes please"}, problem: "true or false"},
		"managed identity":  {env: map[string]string{"FABRIC_USE_MSI": "true"}, problem: "does not support"},
		"msi turned off":    {env: map[string]string{"FABRIC_USE_MSI": "false"}},
		"token file":        {env: map[string]string{"FABRIC_OIDC_TOKEN_FILE_PATH": "/x"}, problem: "does not support"},
		"other cloud":       {env: map[string]string{"FABRIC_ENVIRONMENT": "gcchigh"}, problem: "public cloud"},
		"public cloud":      {env: map[string]string{"FABRIC_ENVIRONMENT": "public"}},
		"endpoint override": {env: map[string]string{"FABRIC_ENDPOINT": "https://example.com"}, problem: "does not support"},
	} {
		a, err := readAuth(tc.model, func(k string) string { return tc.env[k] })
		switch {
		case tc.problem != "":
			if err == nil || !strings.Contains(err.Error(), tc.problem) {
				t.Errorf("%s: got %v", name, err)
			}
		case err != nil:
			t.Errorf("%s: %v", name, err)
		case tc.check != nil && !tc.check(a):
			t.Errorf("%s: got %+v", name, a)
		}
	}
}

func TestCredentialKinds(t *testing.T) {
	for _, a := range []authSettings{
		{useCLI: true},
		{},
		{tenantID: "00000000-0000-0000-0000-000000000000", clientID: "c", clientSecret: "s"},
		{useOIDC: true, tenantID: "00000000-0000-0000-0000-000000000000", clientID: "c", oidcToken: "x"},
	} {
		if _, err := a.credential(); err != nil {
			t.Errorf("%+v: %v", a, err)
		}
	}
}
