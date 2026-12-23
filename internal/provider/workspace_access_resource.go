package provider

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/gustcol/terraform-provider-fabricguard/internal/access"
	"github.com/gustcol/terraform-provider-fabricguard/internal/fabric"
)

var (
	_ resource.ResourceWithConfigure      = (*workspaceAccessResource)(nil)
	_ resource.ResourceWithImportState    = (*workspaceAccessResource)(nil)
	_ resource.ResourceWithValidateConfig = (*workspaceAccessResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*workspaceAccessResource)(nil)
)

const (
	onDestroyKeep   = "keep"
	onDestroyRemove = "remove"
)

var guid = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func guidValidator() validator.String {
	return stringvalidator.RegexMatches(guid, "must be a GUID in lowercase, for example 00000000-0000-0000-0000-000000000000. Use lower() if the source has capitals")
}

func newWorkspaceAccessResource() resource.Resource { return &workspaceAccessResource{} }

type workspaceAccessResource struct{ client *fabric.Client }

type workspaceAccessModel struct {
	ID               types.String `tfsdk:"id"`
	WorkspaceID      types.String `tfsdk:"workspace_id"`
	Access           types.Set    `tfsdk:"access"`
	AllowSelfRemoval types.Bool   `tfsdk:"allow_self_removal"`
	OnlyGroups       types.Bool   `tfsdk:"only_groups"`
	OnDestroy        types.String `tfsdk:"on_destroy"`
	CreateIncomplete types.Bool   `tfsdk:"create_incomplete"`
}

type entryModel struct {
	PrincipalID   types.String `tfsdk:"principal_id"`
	PrincipalType types.String `tfsdk:"principal_type"`
	Role          types.String `tfsdk:"role"`
}

var entryType = types.ObjectType{AttrTypes: map[string]attr.Type{
	"principal_id":   types.StringType,
	"principal_type": types.StringType,
	"role":           types.StringType,
}}

func (r *workspaceAccessResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_workspace_access"
}

func (r *workspaceAccessResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The complete list of who has a role in one Fabric workspace. " +
			"An assignment that is not on the list shows as drift and is **removed** on the next apply.\n\n" +
			"The caller needs the Admin role on the workspace. Do not use this resource together with " +
			"`fabric_workspace_role_assignment` on the same workspace: each would undo the other.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "The workspace ID.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"workspace_id": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "ID of the workspace. Changing it replaces the resource.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:          []validator.String{guidValidator()},
			},
			"access": schema.SetNestedAttribute{
				Required:            true,
				MarkdownDescription: "Everyone who may have a role in the workspace. It must include at least one `Admin`, and each principal appears once.",
				Validators:          []validator.Set{setvalidator.SizeAtLeast(1)},
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"principal_id": schema.StringAttribute{
							Required:            true,
							MarkdownDescription: "Object ID of the user, group or service principal in Microsoft Entra ID. For a service principal this is the object ID, not the client ID.",
							Validators:          []validator.String{guidValidator()},
						},
						"principal_type": schema.StringAttribute{
							Required:            true,
							MarkdownDescription: "`User`, `Group`, `ServicePrincipal` or `ServicePrincipalProfile`.",
							Validators:          []validator.String{stringvalidator.OneOf(access.PrincipalTypes...)},
						},
						"role": schema.StringAttribute{
							Required:            true,
							MarkdownDescription: "`Admin`, `Member`, `Contributor` or `Viewer`.",
							Validators:          []validator.String{stringvalidator.OneOf(access.Roles...)},
						},
					},
				},
			},
			"allow_self_removal": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
				MarkdownDescription: "Allow an apply or destroy to remove or demote the identity that runs Terraform. " +
					"Defaults to `false`. The identity is the `oid` claim of the access token. The check only sees " +
					"direct assignments: it cannot tell whether your access comes from a group.",
			},
			"only_groups": schema.BoolAttribute{
				Optional:            true,
				Computed:            true,
				Default:             booldefault.StaticBool(false),
				MarkdownDescription: "Refuse a configuration that gives a role to a `User`. Defaults to `false`.",
			},
			"on_destroy": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(onDestroyKeep),
				MarkdownDescription: "What `terraform destroy` does. `keep` (default) changes nothing in Fabric and only " +
					"forgets the resource. `remove` removes every assignment except the Admins.",
				Validators: []validator.String{stringvalidator.OneOf(onDestroyKeep, onDestroyRemove)},
			},
			// Kept in state, not in private state: Terraform does not hand
			// private state to the destroy half of replacing a tainted resource.
			"create_incomplete": schema.BoolAttribute{
				Computed: true,
				Default:  booldefault.StaticBool(false),
				MarkdownDescription: "`true` after a first apply that stopped part way. Terraform then replaces the resource, " +
					"and destroying it in that condition removes nothing, whatever `on_destroy` says.",
			},
		},
	}
}

func (r *workspaceAccessResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	client, ok := req.ProviderData.(*fabric.Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("got %T", req.ProviderData))
		return
	}
	r.client = client
}

// entries reads the access set. complete is false while any value is unknown.
func entries(ctx context.Context, set types.Set) (list []access.Entry, complete bool, diags diag.Diagnostics) {
	if set.IsUnknown() || set.IsNull() {
		return nil, false, diags
	}
	complete = true
	for _, v := range set.Elements() {
		obj, ok := v.(types.Object)
		if !ok || obj.IsUnknown() {
			list = append(list, access.Entry{})
			complete = false
			continue
		}
		var m entryModel
		diags.Append(obj.As(ctx, &m, basetypes.ObjectAsOptions{})...)
		if m.PrincipalID.IsUnknown() || m.PrincipalType.IsUnknown() || m.Role.IsUnknown() {
			complete = false
		}
		list = append(list, access.Entry{
			PrincipalID:   m.PrincipalID.ValueString(),
			PrincipalType: m.PrincipalType.ValueString(),
			Role:          m.Role.ValueString(),
		})
	}
	return list, complete, diags
}

func accessSet(ctx context.Context, list []fabric.RoleAssignment) (types.Set, diag.Diagnostics) {
	models := make([]entryModel, 0, len(list))
	for _, a := range list {
		models = append(models, entryModel{
			PrincipalID:   types.StringValue(a.Principal.ID),
			PrincipalType: types.StringValue(a.Principal.Type),
			Role:          types.StringValue(a.Role),
		})
	}
	return types.SetValueFrom(ctx, entryType, models)
}

// matches reports whether the workspace holds exactly the wanted access.
func matches(current []fabric.RoleAssignment, want []access.Entry) bool {
	if len(current) != len(want) {
		return false
	}
	for _, a := range current {
		if !slices.Contains(want, access.Entry{PrincipalID: a.Principal.ID, PrincipalType: a.Principal.Type, Role: a.Role}) {
			return false
		}
	}
	return true
}

func sameAccess(a, b []fabric.RoleAssignment) bool {
	list := make([]access.Entry, 0, len(b))
	for _, x := range b {
		list = append(list, access.Entry{PrincipalID: x.Principal.ID, PrincipalType: x.Principal.Type, Role: x.Role})
	}
	return matches(a, list)
}

func checkProblems(list []access.Entry, onlyGroups bool) (diags diag.Diagnostics) {
	for _, problem := range access.Check(list, onlyGroups) {
		diags.AddAttributeError(path.Root("access"), "Access list not accepted", problem)
	}
	return diags
}

func (r *workspaceAccessResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var m workspaceAccessModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || m.Access.IsUnknown() || m.Access.IsNull() {
		return
	}
	list, _, diags := entries(ctx, m.Access)
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(checkProblems(list, m.OnlyGroups.ValueBool())...)
}

// caller returns the object ID of the signed in identity, or "" with the error.
func (r *workspaceAccessResource) caller(ctx context.Context) (string, error) {
	id, err := r.client.Caller(ctx)
	return id.ObjectID, err
}

// guardSelf enforces allow_self_removal and warns about access through groups.
func guardSelf(ops []access.Op, current []fabric.RoleAssignment, caller string, callerErr error, allow bool) (diags diag.Diagnostics) {
	takes := slices.ContainsFunc(ops, access.Op.Takes)
	if !takes {
		return diags
	}
	if callerErr != nil {
		if !allow {
			diags.AddError("Cannot tell who is running Terraform",
				callerErr.Error()+". Without this the provider cannot protect your own access. Set allow_self_removal = true to go on anyway.")
		}
		return diags
	}
	if op, ok := access.Self(ops, caller); ok && !allow {
		diags.AddError("This would take away your own access",
			fmt.Sprintf("The identity running Terraform (object ID %s) is in the workspace, and this change would %s. "+
				"Keep it in access with its current role or a stronger one, or set allow_self_removal = true if you mean it.", caller, op))
	}
	admin := slices.ContainsFunc(current, func(a fabric.RoleAssignment) bool {
		return a.Principal.ID == caller && a.Role == access.Admin
	})
	if admin {
		return diags
	}
	var groups []string
	for _, op := range ops {
		if op.Takes() && op.PrincipalType == "Group" {
			groups = append(groups, op.PrincipalID)
		}
	}
	if len(groups) > 0 {
		diags.AddWarning("Your access may come from one of these groups",
			fmt.Sprintf("The identity running Terraform (object ID %s) is not listed directly as Admin, and this change takes access from: %s. "+
				"The provider cannot read group membership. If you are in one of these groups, you may lose access.", caller, strings.Join(groups, ", ")))
	}
	return diags
}

func (r *workspaceAccessResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if r.client == nil {
		return
	}
	var plan, state workspaceAccessModel
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	}
	if req.Plan.Raw.IsNull() {
		r.planDestroy(ctx, state, resp)
		return
	}
	resp.Diagnostics.Append(resp.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || plan.WorkspaceID.IsUnknown() || plan.AllowSelfRemoval.IsUnknown() {
		return
	}
	adopting := req.State.Raw.IsNull() || !state.WorkspaceID.Equal(plan.WorkspaceID)
	if !adopting && state.Access.Equal(plan.Access) {
		return
	}
	want, complete, diags := entries(ctx, plan.Access)
	resp.Diagnostics.Append(diags...)
	if !complete || diags.HasError() {
		return
	}

	workspace := plan.WorkspaceID.ValueString()
	current, err := r.client.ListRoleAssignments(ctx, workspace)
	if err != nil {
		if !fabric.HasCode(err, "WorkspaceNotFound") {
			resp.Diagnostics.AddWarning("Could not check the current access while planning",
				"The same checks run again during apply. "+err.Error())
		}
		return
	}
	caller, callerErr := r.caller(ctx)
	ops, err := access.Changes(current, want, caller)
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("access"), "Access list does not fit the workspace", err.Error())
		return
	}
	resp.Diagnostics.Append(guardSelf(ops, current, caller, callerErr, plan.AllowSelfRemoval.ValueBool())...)

	// On first apply the plan cannot show what is already there, so say it.
	if adopting {
		var taken []string
		for _, op := range ops {
			if op.Takes() {
				taken = append(taken, "  - "+op.String())
			}
		}
		if len(taken) > 0 {
			resp.Diagnostics.AddWarning("Applying this removes access that exists now",
				fmt.Sprintf("Workspace %s has access that is not in the configuration. Apply will:\n%s", workspace, strings.Join(taken, "\n")))
		}
	}
}

func (r *workspaceAccessResource) planDestroy(ctx context.Context, state workspaceAccessModel, resp *resource.ModifyPlanResponse) {
	if state.WorkspaceID.ValueString() == "" {
		return
	}
	if state.OnDestroy.ValueString() != onDestroyRemove {
		resp.Diagnostics.AddWarning("Access stays in the workspace",
			fmt.Sprintf("on_destroy is %q, so destroy only removes this resource from state. Everyone keeps their role in workspace %s.",
				onDestroyKeep, state.WorkspaceID.ValueString()))
		return
	}
	current, err := r.client.ListRoleAssignments(ctx, state.WorkspaceID.ValueString())
	if err != nil {
		return // Delete reports it.
	}
	caller, callerErr := r.caller(ctx)
	ops := access.Removals(current, caller)
	resp.Diagnostics.Append(guardSelf(ops, current, caller, callerErr, state.AllowSelfRemoval.ValueBool())...)
	resp.Diagnostics.AddWarning("Destroy removes access",
		fmt.Sprintf("on_destroy is %q, so destroy removes %d assignments from workspace %s. Admins stay.",
			onDestroyRemove, len(ops), state.WorkspaceID.ValueString()))
}

type applyResult struct {
	current []fabric.RoleAssignment
	// changed is true when the workspace is not as it was before.
	changed bool
}

// reconcile makes the workspace match the plan.
func (r *workspaceAccessResource) reconcile(ctx context.Context, m workspaceAccessModel) (res applyResult, diags diag.Diagnostics) {
	want, complete, d := entries(ctx, m.Access)
	diags.Append(d...)
	if !complete {
		diags.AddError("Access list not fully known", "All values must be known during apply.")
	}
	if diags.HasError() {
		return res, diags
	}
	diags.Append(checkProblems(want, m.OnlyGroups.ValueBool())...)
	if diags.HasError() {
		return res, diags
	}

	workspace := m.WorkspaceID.ValueString()
	before, err := r.client.ListRoleAssignments(ctx, workspace)
	if err != nil {
		diags.AddError("Cannot read the workspace access list", err.Error())
		return res, diags
	}
	res.current = before

	caller, callerErr := r.caller(ctx)
	ops, err := access.Changes(before, want, caller)
	if err != nil {
		diags.AddAttributeError(path.Root("access"), "Access list does not fit the workspace", err.Error())
		return res, diags
	}
	diags.Append(guardSelf(ops, before, caller, callerErr, m.AllowSelfRemoval.ValueBool())...)
	if diags.HasError() || len(ops) == 0 {
		return res, diags
	}

	tracked, _, runErr := access.Run(ctx, r.client, workspace, before, ops)
	res.current, err = r.confirm(ctx, workspace, tracked, want, runErr == nil)
	res.changed = !sameAccess(before, res.current)

	switch {
	case runErr != nil:
		detail := runErr.Error() + ". The apply stopped there. State holds the access list as it is now; run apply again after fixing the cause."
		if fabric.HasCode(runErr, "InsufficientPrivileges") {
			detail += " Changing and removing assignments needs the Admin role on the workspace."
		}
		diags.AddError("Apply stopped part way", detail)
	case err != nil:
		diags.AddError("Cannot confirm the result", "The changes were sent, but reading the workspace back failed: "+err.Error())
	case !matches(res.current, want):
		diags.AddError("The workspace does not match the configuration",
			"Every change was accepted, but the access list read afterwards is different. Someone else may be changing it. Run plan again.")
	}
	return res, diags
}

// confirm reads the workspace again after changes. It keeps going when the run
// was cancelled, so that state still gets the truth. If the read fails it
// returns the list tracked while applying.
func (r *workspaceAccessResource) confirm(ctx context.Context, workspace string, tracked []fabric.RoleAssignment, want []access.Entry, ok bool) ([]fabric.RoleAssignment, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	for attempt := 1; ; attempt++ {
		now, err := r.client.ListRoleAssignments(ctx, workspace)
		if err != nil {
			return tracked, err
		}
		// The list can lag behind a change for a moment.
		if !ok || matches(now, want) || attempt == 4 {
			return now, nil
		}
		if err := r.client.Pause(ctx, time.Duration(attempt)*2*time.Second); err != nil {
			return now, nil
		}
	}
}

func (r *workspaceAccessResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var m workspaceAccessModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	res, diags := r.reconcile(ctx, m)
	resp.Diagnostics.Append(diags...)
	m.ID = m.WorkspaceID
	if diags.HasError() {
		// Nothing changed: leave no state behind.
		if !res.changed {
			return
		}
		// Terraform marks this resource as tainted. Remember that it never
		// finished, so that replacing it does not remove anything.
		m.CreateIncomplete = types.BoolValue(true)
		var d diag.Diagnostics
		m.Access, d = accessSet(ctx, res.current)
		resp.Diagnostics.Append(d...)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *workspaceAccessResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var m workspaceAccessModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	current, err := r.client.ListRoleAssignments(ctx, m.WorkspaceID.ValueString())
	if fabric.HasCode(err, "WorkspaceNotFound") {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the workspace access list",
			err.Error()+". Listing assignments needs the Member role or higher on the workspace.")
		return
	}
	var d diag.Diagnostics
	m.Access, d = accessSet(ctx, current)
	resp.Diagnostics.Append(d...)
	m.ID = m.WorkspaceID
	// These are not stored in Fabric. After an import they take the defaults.
	if m.AllowSelfRemoval.IsNull() {
		m.AllowSelfRemoval = types.BoolValue(false)
	}
	if m.OnlyGroups.IsNull() {
		m.OnlyGroups = types.BoolValue(false)
	}
	if m.OnDestroy.IsNull() {
		m.OnDestroy = types.StringValue(onDestroyKeep)
	}
	if m.CreateIncomplete.IsNull() {
		m.CreateIncomplete = types.BoolValue(false)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *workspaceAccessResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var m, prior workspaceAccessModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &m)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	res, diags := r.reconcile(ctx, m)
	resp.Diagnostics.Append(diags...)
	if diags.HasError() {
		// Keep the old settings and record the access list as it is.
		m = prior
		if res.current != nil {
			var d diag.Diagnostics
			m.Access, d = accessSet(ctx, res.current)
			resp.Diagnostics.Append(d...)
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *workspaceAccessResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var m workspaceAccessModel
	resp.Diagnostics.Append(req.State.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() || m.OnDestroy.ValueString() != onDestroyRemove {
		return
	}
	if m.CreateIncomplete.ValueBool() {
		resp.Diagnostics.AddWarning("Nothing was removed",
			"The first apply of this resource did not finish, so replacing or destroying it leaves every assignment in place.")
		return
	}

	workspace := m.WorkspaceID.ValueString()
	current, err := r.client.ListRoleAssignments(ctx, workspace)
	if fabric.HasCode(err, "WorkspaceNotFound") {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the workspace access list", err.Error())
		return
	}
	caller, callerErr := r.caller(ctx)
	ops := access.Removals(current, caller)
	resp.Diagnostics.Append(guardSelf(ops, current, caller, callerErr, m.AllowSelfRemoval.ValueBool())...)
	if resp.Diagnostics.HasError() {
		return
	}
	tracked, _, err := access.Run(ctx, r.client, workspace, current, ops)
	if err == nil {
		return
	}
	resp.Diagnostics.AddError("Destroy stopped part way", err.Error())
	if now, listErr := r.confirm(ctx, workspace, tracked, nil, false); listErr == nil {
		tracked = now
	}
	var d diag.Diagnostics
	m.Access, d = accessSet(ctx, tracked)
	resp.Diagnostics.Append(d...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}

func (r *workspaceAccessResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	id := strings.ToLower(strings.TrimSpace(req.ID))
	if !guid.MatchString(id) {
		resp.Diagnostics.AddError("Invalid import ID", "Import with the workspace ID, for example 00000000-0000-0000-0000-000000000000.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("workspace_id"), id)...)
}
