package provider

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/gustcol/terraform-provider-fabricguard/internal/access"
	"github.com/gustcol/terraform-provider-fabricguard/internal/fabric"
)

var _ datasource.DataSourceWithConfigure = (*accessReviewDataSource)(nil)

const (
	defaultMaxAdmins     = 3
	defaultMaxWorkspaces = 100

	findingDirectUser    = "direct_user"
	findingTooManyAdmins = "too_many_admins"
	findingNoGroupAdmin  = "no_group_admin"
)

func newAccessReviewDataSource() datasource.DataSource { return &accessReviewDataSource{} }

type accessReviewDataSource struct{ client *fabric.Client }

type accessReviewModel struct {
	NameRegex     types.String      `tfsdk:"name_regex"`
	MaxAdmins     types.Int64       `tfsdk:"max_admins"`
	MaxWorkspaces types.Int64       `tfsdk:"max_workspaces"`
	Workspaces    []reviewWorkspace `tfsdk:"workspaces"`
	Findings      []reviewFinding   `tfsdk:"findings"`
}

type reviewWorkspace struct {
	ID         types.String  `tfsdk:"id"`
	Name       types.String  `tfsdk:"name"`
	CapacityID types.String  `tfsdk:"capacity_id"`
	Access     []reviewEntry `tfsdk:"access"`
}

type reviewEntry struct {
	PrincipalID   types.String `tfsdk:"principal_id"`
	PrincipalType types.String `tfsdk:"principal_type"`
	Role          types.String `tfsdk:"role"`
}

type reviewFinding struct {
	Code          types.String `tfsdk:"code"`
	WorkspaceID   types.String `tfsdk:"workspace_id"`
	WorkspaceName types.String `tfsdk:"workspace_name"`
	PrincipalID   types.String `tfsdk:"principal_id"`
	Role          types.String `tfsdk:"role"`
	Message       types.String `tfsdk:"message"`
}

func (d *accessReviewDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_access_review"
}

func (d *accessReviewDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	computed := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Computed: true, MarkdownDescription: description}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Lists active workspaces of the tenant with who has a role in each, and points out access that usually needs a second look. " +
			"Personal workspaces are left out. Reads only.\n\n" +
			"**Permission.** The caller must be a Fabric administrator, or a service principal in a security group allowed by the tenant setting " +
			"*Service principals can access read-only admin APIs*.\n\n" +
			"**Rate limit.** The admin API allows 200 requests an hour, and this data source makes one per workspace plus one per page of workspaces. " +
			"Terraform reads it during plan and again during apply. Use `name_regex` to keep the list short.\n\n" +
			"User names and email addresses are not saved to state. Principals appear as object IDs.",
		Attributes: map[string]schema.Attribute{
			"name_regex": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Only review workspaces whose name matches this [RE2](https://github.com/google/re2/wiki/Syntax) expression.",
			},
			"max_admins": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "A workspace with more Admin assignments than this is reported. A group counts as one. Defaults to 3.",
				Validators:          []validator.Int64{int64validator.AtLeast(1)},
			},
			"max_workspaces": schema.Int64Attribute{
				Optional: true,
				MarkdownDescription: "Fail, without reading any access list, when more workspaces than this match. " +
					"A review never returns part of the answer. Defaults to 100.",
				Validators: []validator.Int64{int64validator.AtLeast(1)},
			},
			"workspaces": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "The reviewed workspaces, sorted by name.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"id":          computed("Workspace ID."),
					"name":        computed("Workspace name."),
					"capacity_id": computed("ID of the capacity the workspace is on, empty if the API gives none."),
					"access": schema.ListNestedAttribute{
						Computed:            true,
						MarkdownDescription: "Who has a role.",
						NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
							"principal_id":   computed("Object ID in Microsoft Entra ID."),
							"principal_type": computed("Type of principal."),
							"role":           computed("Workspace role."),
						}},
					},
				}},
			},
			"findings": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "What was found. Empty when nothing stands out.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"code":           computed("`direct_user`: a role given to a person instead of a group. `too_many_admins`: more Admins than `max_admins`. `no_group_admin`: no group is Admin."),
					"workspace_id":   computed("Workspace ID."),
					"workspace_name": computed("Workspace name."),
					"principal_id":   computed("The user, for `direct_user`. Null otherwise."),
					"role":           computed("The user's role, for `direct_user`. Null otherwise."),
					"message":        computed("The finding in words."),
				}},
			},
		},
	}
}

func (d *accessReviewDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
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

func (d *accessReviewDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m accessReviewModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var filter *regexp.Regexp
	if !m.NameRegex.IsNull() {
		var err error
		if filter, err = regexp.Compile(m.NameRegex.ValueString()); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("name_regex"), "Invalid regular expression", err.Error())
			return
		}
	}
	maxAdmins, maxWorkspaces := int64(defaultMaxAdmins), int64(defaultMaxWorkspaces)
	if !m.MaxAdmins.IsNull() {
		maxAdmins = m.MaxAdmins.ValueInt64()
	}
	if !m.MaxWorkspaces.IsNull() {
		maxWorkspaces = m.MaxWorkspaces.ValueInt64()
	}

	all, err := d.client.ListWorkspaces(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Cannot list workspaces with the admin API", adminHint(err))
		return
	}
	if filter != nil {
		all = slices.DeleteFunc(all, func(w fabric.Workspace) bool { return !filter.MatchString(w.Name) })
	}
	if int64(len(all)) > maxWorkspaces {
		resp.Diagnostics.AddError("Too many workspaces to review",
			fmt.Sprintf("%d workspaces match, more than max_workspaces (%d). Narrow name_regex, or raise max_workspaces knowing that "+
				"the admin API allows 200 requests an hour.", len(all), maxWorkspaces))
		return
	}
	slices.SortFunc(all, func(a, b fabric.Workspace) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.ID, b.ID))
	})

	m.Workspaces = []reviewWorkspace{}
	m.Findings = []reviewFinding{}
	for _, w := range all {
		list, err := d.client.ListWorkspaceAccess(ctx, w.ID)
		if fabric.HasCode(err, "EntityNotFound", "WorkspaceNotFound") {
			resp.Diagnostics.AddWarning("Workspace disappeared during the review",
				fmt.Sprintf("Workspace %q (%s) was listed but could not be read. It is not part of the result.", w.Name, w.ID))
			continue
		}
		if err != nil {
			resp.Diagnostics.AddError(fmt.Sprintf("Cannot read the access list of workspace %q", w.Name), adminHint(err))
			return
		}
		slices.SortFunc(list, func(a, b fabric.RoleAssignment) int { return strings.Compare(a.Principal.ID, b.Principal.ID) })

		entry := reviewWorkspace{
			ID:         types.StringValue(w.ID),
			Name:       types.StringValue(w.Name),
			CapacityID: types.StringValue(w.CapacityID),
			Access:     []reviewEntry{},
		}
		for _, a := range list {
			entry.Access = append(entry.Access, reviewEntry{
				PrincipalID:   types.StringValue(a.Principal.ID),
				PrincipalType: types.StringValue(a.Principal.Type),
				Role:          types.StringValue(a.Role),
			})
		}
		m.Workspaces = append(m.Workspaces, entry)
		m.Findings = append(m.Findings, review(w, list, maxAdmins)...)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

// review applies the three checks to one workspace.
func review(w fabric.Workspace, list []fabric.RoleAssignment, maxAdmins int64) []reviewFinding {
	finding := func(code, principal, role, message string) reviewFinding {
		f := reviewFinding{
			Code:          types.StringValue(code),
			WorkspaceID:   types.StringValue(w.ID),
			WorkspaceName: types.StringValue(w.Name),
			PrincipalID:   types.StringNull(),
			Role:          types.StringNull(),
			Message:       types.StringValue(message),
		}
		if principal != "" {
			f.PrincipalID, f.Role = types.StringValue(principal), types.StringValue(role)
		}
		return f
	}

	var out []reviewFinding
	var admins int64
	groupAdmin := false
	for _, a := range list {
		if a.Role == access.Admin {
			admins++
			groupAdmin = groupAdmin || a.Principal.Type == "Group"
		}
		if a.Principal.Type == "User" {
			out = append(out, finding(findingDirectUser, a.Principal.ID, a.Role,
				fmt.Sprintf("Workspace %q gives the %s role directly to user %s.", w.Name, a.Role, a.Principal.ID)))
		}
	}
	if admins > maxAdmins {
		out = append(out, finding(findingTooManyAdmins, "", "",
			fmt.Sprintf("Workspace %q has %d Admin assignments, more than %d.", w.Name, admins, maxAdmins)))
	}
	if !groupAdmin {
		out = append(out, finding(findingNoGroupAdmin, "", "",
			fmt.Sprintf("Workspace %q has no group as Admin.", w.Name)))
	}
	return out
}

func adminHint(err error) string {
	if fabric.HasStatus(err, 401) || fabric.HasStatus(err, 403) {
		return err.Error() + ". The admin API needs a Fabric administrator, or a service principal allowed by the tenant setting " +
			"\"Service principals can access read-only admin APIs\"."
	}
	return err.Error()
}
