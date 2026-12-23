package provider

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/gustcol/terraform-provider-fabricguard/internal/fabric"
)

var _ datasource.DataSourceWithConfigure = (*tenantPostureDataSource)(nil)

func newTenantPostureDataSource() datasource.DataSource { return &tenantPostureDataSource{} }

type tenantPostureDataSource struct{ client *fabric.Client }

type tenantPostureModel struct {
	AdditionalSettings types.Set        `tfsdk:"additional_settings"`
	IgnoredSettings    types.Set        `tfsdk:"ignored_settings"`
	CheckedSettings    []types.String   `tfsdk:"checked_settings"`
	MissingSettings    []types.String   `tfsdk:"missing_settings"`
	Findings           []postureFinding `tfsdk:"findings"`
}

type postureFinding struct {
	SettingName        types.String            `tfsdk:"setting_name"`
	Title              types.String            `tfsdk:"title"`
	Reason             types.String            `tfsdk:"reason"`
	DocumentationURL   types.String            `tfsdk:"documentation_url"`
	ExcludedGroupCount types.Int64             `tfsdk:"excluded_group_count"`
	Properties         map[string]types.String `tfsdk:"properties"`
}

func (d *tenantPostureDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_tenant_posture"
}

func (d *tenantPostureDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	names := make([]string, len(baseline))
	for i, b := range baseline {
		names[i] = "`" + b.name + "`"
	}
	computed := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Computed: true, MarkdownDescription: description}
	}
	settingNames := []validator.Set{setvalidator.ValueStringsAre(stringvalidator.LengthAtLeast(1))}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Reads the tenant settings and reports risky ones that are on for the whole organization instead of chosen security groups. Reads only.\n\n" +
			"**The baseline is an opinion of this project.** It is not a Microsoft or CIS benchmark. A finding means \"check this\", not \"this is wrong\". " +
			"A setting that is off, or limited to security groups, is not reported.\n\n" +
			"Baseline: " + strings.Join(names, ", ") + ".\n\n" +
			"**Permission.** The caller must be a Fabric administrator, or a service principal in a security group allowed by the tenant setting " +
			"*Service principals can access read-only admin APIs*. The API allows 25 requests a minute.",
		Attributes: map[string]schema.Attribute{
			"additional_settings": schema.SetAttribute{
				Optional:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "API names of more settings to report when on for the whole organization.",
				Validators:          settingNames,
			},
			"ignored_settings": schema.SetAttribute{
				Optional:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "API names to leave out, for risks you accept.",
				Validators:          settingNames,
			},
			"checked_settings": schema.ListAttribute{
				Computed:            true,
				ElementType:         types.StringType,
				MarkdownDescription: "Names that were looked for.",
			},
			"missing_settings": schema.ListAttribute{
				Computed:    true,
				ElementType: types.StringType,
				MarkdownDescription: "Names that were looked for and that the tenant did not return. Microsoft adds and renames settings, " +
					"and a name may be mistyped. Nothing is known about these, so check this list too.",
			},
			"findings": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "Settings that are on for the whole organization.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"setting_name":      computed("API name of the setting."),
					"title":             computed("Name shown in the admin portal."),
					"reason":            computed("Why it is in the list."),
					"documentation_url": computed("Microsoft documentation."),
					"excluded_group_count": schema.Int64Attribute{
						Computed:            true,
						MarkdownDescription: "Number of security groups carved out. The setting is still on for everyone else.",
					},
					"properties": schema.MapAttribute{
						Computed:            true,
						ElementType:         types.StringType,
						MarkdownDescription: "Extra options of the setting, as the API returns them.",
					},
				}},
			},
		},
	}
}

func (d *tenantPostureDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*fabric.Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("got %T", req.ProviderData))
		return
	}
	d.client = client
}

func (d *tenantPostureDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m tenantPostureModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var additional, ignored []string
	if !m.AdditionalSettings.IsNull() {
		resp.Diagnostics.Append(m.AdditionalSettings.ElementsAs(ctx, &additional, false)...)
	}
	if !m.IgnoredSettings.IsNull() {
		resp.Diagnostics.Append(m.IgnoredSettings.ElementsAs(ctx, &ignored, false)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}

	wanted := map[string]baselineSetting{}
	for _, b := range baseline {
		wanted[b.name] = b
	}
	for _, name := range additional {
		if _, ok := wanted[name]; !ok {
			wanted[name] = baselineSetting{name, "Added through additional_settings.", docIndex}
		}
	}
	for _, name := range ignored {
		delete(wanted, name)
	}

	settings, err := d.client.ListTenantSettings(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the tenant settings", adminHint(err))
		return
	}
	live := map[string]fabric.TenantSetting{}
	for _, s := range settings {
		live[s.Name] = s
	}

	names := make([]string, 0, len(wanted))
	for name := range wanted {
		names = append(names, name)
	}
	slices.Sort(names)

	m.CheckedSettings, m.MissingSettings, m.Findings = []types.String{}, []types.String{}, []postureFinding{}
	var missing []string
	for _, name := range names {
		m.CheckedSettings = append(m.CheckedSettings, types.StringValue(name))
		s, ok := live[name]
		if !ok {
			m.MissingSettings = append(m.MissingSettings, types.StringValue(name))
			missing = append(missing, name)
			continue
		}
		if !s.Enabled || len(s.EnabledGroups) > 0 {
			continue
		}
		properties := map[string]types.String{}
		for _, p := range s.Properties {
			properties[p.Name] = types.StringValue(p.Value)
		}
		m.Findings = append(m.Findings, postureFinding{
			SettingName:        types.StringValue(name),
			Title:              types.StringValue(s.Title),
			Reason:             types.StringValue(wanted[name].reason),
			DocumentationURL:   types.StringValue(wanted[name].url),
			ExcludedGroupCount: types.Int64Value(int64(len(s.ExcludedGroups))),
			Properties:         properties,
		})
	}
	if len(missing) > 0 {
		resp.Diagnostics.AddWarning("Some tenant settings were not found",
			"The tenant did not return: "+strings.Join(missing, ", ")+". They were not checked. See missing_settings.")
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
