// Package provider implements the fabricguard Terraform provider.
package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/gustcol/terraform-provider-fabricguard/internal/fabric"
)

var _ provider.Provider = (*fabricguardProvider)(nil)

type fabricguardProvider struct {
	version string
	// testClient replaces authentication and the endpoint. Only tests in this
	// package can set it, so users cannot point the provider somewhere else.
	testClient func() (*fabric.Client, error)
}

// New returns the provider.
func New(version string) func() provider.Provider {
	return func() provider.Provider {
		return &fabricguardProvider{version: version}
	}
}

type providerModel struct {
	TenantID     types.String `tfsdk:"tenant_id"`
	ClientID     types.String `tfsdk:"client_id"`
	ClientSecret types.String `tfsdk:"client_secret"`
	OIDCToken    types.String `tfsdk:"oidc_token"`
	UseOIDC      types.Bool   `tfsdk:"use_oidc"`
	UseCLI       types.Bool   `tfsdk:"use_cli"`
}

func (p *fabricguardProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "fabricguard"
	resp.Version = p.version
}

func (p *fabricguardProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Guard rails for Microsoft Fabric: the complete access list of a workspace, an access review and a tenant settings check. " +
			"Use it next to the official `microsoft/fabric` provider. It reads the same authentication environment variables. " +
			"This is an independent project. It is not made or endorsed by Microsoft.",
		Attributes: map[string]schema.Attribute{
			"tenant_id": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Microsoft Entra tenant ID. Environment variable: `FABRIC_TENANT_ID`.",
			},
			"client_id": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Client ID of the app registration. Environment variable: `FABRIC_CLIENT_ID`.",
			},
			"client_secret": schema.StringAttribute{
				Optional:            true,
				Sensitive:           true,
				MarkdownDescription: "Client secret. Prefer OIDC, which needs no stored secret. Environment variable: `FABRIC_CLIENT_SECRET`.",
			},
			"oidc_token": schema.StringAttribute{
				Optional:            true,
				Sensitive:           true,
				MarkdownDescription: "ID token from your CI system, exchanged for a Fabric token. Environment variable: `FABRIC_OIDC_TOKEN`.",
			},
			"use_oidc": schema.BoolAttribute{
				Optional:            true,
				MarkdownDescription: "Sign in with `oidc_token`. Environment variable: `FABRIC_USE_OIDC`.",
			},
			"use_cli": schema.BoolAttribute{
				Optional:            true,
				MarkdownDescription: "Sign in with the Azure CLI. This is also what happens when no other method is set. Environment variable: `FABRIC_USE_CLI`.",
			},
		},
	}
}

// Settings the official provider accepts and this one does not. Failing is
// better than signing in as someone else or calling another cloud.
var unsupportedEnv = []string{
	"FABRIC_USE_MSI",
	"FABRIC_USE_DEV_CLI",
	"FABRIC_CLIENT_CERTIFICATE",
	"FABRIC_CLIENT_CERTIFICATE_FILE_PATH",
	"FABRIC_CLIENT_ID_FILE_PATH",
	"FABRIC_CLIENT_SECRET_FILE_PATH",
	"FABRIC_OIDC_TOKEN_FILE_PATH",
	"FABRIC_OIDC_REQUEST_URL",
	"FABRIC_AZURE_DEVOPS_SERVICE_CONNECTION_ID",
	"FABRIC_ENDPOINT",
}

type authSettings struct {
	tenantID, clientID, clientSecret, oidcToken string
	useOIDC, useCLI                             bool
}

func readAuth(m providerModel, getenv func(string) string) (authSettings, error) {
	for _, name := range unsupportedEnv {
		if v := getenv(name); v != "" && v != "false" {
			return authSettings{}, fmt.Errorf("%s is set, and this provider does not support it. It supports the Azure CLI, a client secret and an OIDC token in the public cloud. Unset it for fabricguard", name)
		}
	}
	if v := getenv("FABRIC_ENVIRONMENT"); v != "" && v != "public" {
		return authSettings{}, fmt.Errorf("FABRIC_ENVIRONMENT is %q, and this provider only works with the public cloud", v)
	}

	text := func(v types.String, env string) string {
		if !v.IsNull() {
			return v.ValueString()
		}
		return getenv(env)
	}
	var badBool error
	flag := func(v types.Bool, env string) bool {
		if !v.IsNull() {
			return v.ValueBool()
		}
		s := getenv(env)
		if s == "" {
			return false
		}
		b, err := strconv.ParseBool(s)
		if err != nil {
			badBool = fmt.Errorf("%s must be true or false, got %q", env, s)
		}
		return b
	}

	a := authSettings{
		tenantID:     text(m.TenantID, "FABRIC_TENANT_ID"),
		clientID:     text(m.ClientID, "FABRIC_CLIENT_ID"),
		clientSecret: text(m.ClientSecret, "FABRIC_CLIENT_SECRET"),
		oidcToken:    text(m.OIDCToken, "FABRIC_OIDC_TOKEN"),
		useOIDC:      flag(m.UseOIDC, "FABRIC_USE_OIDC"),
		useCLI:       flag(m.UseCLI, "FABRIC_USE_CLI"),
	}
	switch {
	case badBool != nil:
		return a, badBool
	case a.useOIDC && a.useCLI:
		return a, errors.New("use_oidc and use_cli cannot both be true")
	case a.useOIDC && (a.tenantID == "" || a.clientID == "" || a.oidcToken == ""):
		return a, errors.New("OIDC needs tenant_id, client_id and oidc_token (FABRIC_TENANT_ID, FABRIC_CLIENT_ID and FABRIC_OIDC_TOKEN)")
	case a.useOIDC && a.clientSecret != "":
		return a, errors.New("remove the client secret when use_oidc is true")
	case !a.useOIDC && !a.useCLI && a.clientSecret != "" && (a.tenantID == "" || a.clientID == ""):
		return a, errors.New("a client secret needs tenant_id and client_id")
	}
	return a, nil
}

func (a authSettings) credential() (azcore.TokenCredential, error) {
	// Pin the public cloud so that AZURE_AUTHORITY_HOST cannot redirect sign-in.
	opts := azcore.ClientOptions{Cloud: cloud.AzurePublic}
	switch {
	case a.useOIDC:
		token := a.oidcToken
		return azidentity.NewClientAssertionCredential(a.tenantID, a.clientID,
			func(context.Context) (string, error) { return token, nil },
			&azidentity.ClientAssertionCredentialOptions{ClientOptions: opts})
	case !a.useCLI && a.clientSecret != "":
		return azidentity.NewClientSecretCredential(a.tenantID, a.clientID, a.clientSecret,
			&azidentity.ClientSecretCredentialOptions{ClientOptions: opts})
	default:
		return azidentity.NewAzureCLICredential(&azidentity.AzureCLICredentialOptions{TenantID: a.tenantID})
	}
}

func (p *fabricguardProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var m providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	for name, v := range map[string]interface{ IsUnknown() bool }{
		"tenant_id": m.TenantID, "client_id": m.ClientID, "client_secret": m.ClientSecret,
		"oidc_token": m.OIDCToken, "use_oidc": m.UseOIDC, "use_cli": m.UseCLI,
	} {
		if v.IsUnknown() {
			resp.Diagnostics.AddAttributeError(path.Root(name), "Unknown provider setting",
				"The value is not known yet. Use a value known at plan time or the environment variable.")
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}

	client, err := p.client(m)
	if err != nil {
		resp.Diagnostics.AddError("Cannot set up the Fabric client", err.Error())
		return
	}
	resp.ResourceData = client
	resp.DataSourceData = client
}

func (p *fabricguardProvider) client(m providerModel) (*fabric.Client, error) {
	if p.testClient != nil {
		return p.testClient()
	}
	a, err := readAuth(m, os.Getenv)
	if err != nil {
		return nil, err
	}
	cred, err := a.credential()
	if err != nil {
		return nil, err
	}
	return fabric.New(cred, fabric.Options{UserAgent: "terraform-provider-fabricguard/" + p.version})
}

func (p *fabricguardProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{newWorkspaceAccessResource}
}

func (p *fabricguardProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{newAccessReviewDataSource, newTenantPostureDataSource}
}
