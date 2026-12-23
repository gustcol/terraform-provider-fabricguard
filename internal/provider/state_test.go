package provider

import (
	"context"
	"slices"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/gustcol/terraform-provider-fabricguard/internal/fabrictest"
)

// These tests call the resource directly to see the state written by a failed
// apply. A Terraform run would refresh it and hide a wrong value.

func model(t *testing.T, onDestroy string, rows ...row) workspaceAccessModel {
	t.Helper()
	var list []entryModel
	for _, r := range rows {
		list = append(list, entryModel{types.StringValue(r.id), types.StringValue(r.kind), types.StringValue(r.role)})
	}
	set, diags := types.SetValueFrom(context.Background(), entryType, list)
	if diags.HasError() {
		t.Fatal(diags)
	}
	return workspaceAccessModel{
		ID: types.StringValue(wsID), WorkspaceID: types.StringValue(wsID), Access: set,
		AllowSelfRemoval: types.BoolValue(false), OnlyGroups: types.BoolValue(false),
		OnDestroy: types.StringValue(onDestroy), CreateIncomplete: types.BoolValue(false),
	}
}

func direct(t *testing.T, s *fabrictest.Server) (*workspaceAccessResource, tfsdk.State) {
	t.Helper()
	client, err := s.Client()
	if err != nil {
		t.Fatal(err)
	}
	r := &workspaceAccessResource{client: client}
	var schema resource.SchemaResponse
	r.Schema(context.Background(), resource.SchemaRequest{}, &schema)
	null := tftypes.NewValue(schema.Schema.Type().TerraformType(context.Background()), nil)
	return r, tfsdk.State{Schema: schema.Schema, Raw: null}
}

func filled(t *testing.T, empty tfsdk.State, m workspaceAccessModel) tfsdk.State {
	t.Helper()
	if diags := empty.Set(context.Background(), &m); diags.HasError() {
		t.Fatal(diags)
	}
	return empty
}

func stateAccess(t *testing.T, state tfsdk.State) (workspaceAccessModel, []string) {
	t.Helper()
	var m workspaceAccessModel
	if diags := state.Get(context.Background(), &m); diags.HasError() {
		t.Fatal(diags)
	}
	list, _, diags := entries(context.Background(), m.Access)
	if diags.HasError() {
		t.Fatal(diags)
	}
	var out []string
	for _, e := range list {
		out = append(out, e.PrincipalID+"="+e.Role)
	}
	slices.Sort(out)
	return m, out
}

func TestStateAfterFailedCreate(t *testing.T) {
	s := fake(t)
	s.Fail("POST", grp2, 500)
	r, empty := direct(t, s)
	plan := filled(t, empty, model(t, "remove", meAdmin, row{grp1, "Group", "Viewer"}, row{grp2, "Group", "Viewer"}))

	resp := resource.CreateResponse{State: empty}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(plan)}, &resp)
	if !resp.Diagnostics.HasError() {
		t.Fatal("expected an error")
	}
	m, got := stateAccess(t, resp.State)
	if want := []string{me + "=Admin", grp1 + "=Viewer"}; !slices.Equal(got, want) {
		t.Errorf("state %v, want %v", got, want)
	}
	if !m.CreateIncomplete.ValueBool() {
		t.Error("create_incomplete is not set")
	}
}

func TestNoStateWhenNothingChanged(t *testing.T) {
	s := fake(t)
	s.Fail("POST", grp1, 500)
	r, empty := direct(t, s)
	plan := filled(t, empty, model(t, "keep", meAdmin, row{grp1, "Group", "Viewer"}))

	resp := resource.CreateResponse{State: empty}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(plan)}, &resp)
	if !resp.Diagnostics.HasError() || !resp.State.Raw.IsNull() {
		t.Fatalf("diagnostics %v, state null: %v", resp.Diagnostics, resp.State.Raw.IsNull())
	}
}

func TestStateAfterFailedUpdate(t *testing.T) {
	s := fake(t)
	s.Grant(wsID, fabrictest.Assignment(grp1, "Group", "Viewer"))
	s.Fail("PATCH", grp1, 500)
	r, empty := direct(t, s)
	prior := filled(t, empty, model(t, "keep", meAdmin, row{grp1, "Group", "Viewer"}))
	plan := filled(t, empty, model(t, "remove", meAdmin, row{grp1, "Group", "Member"}, row{grp2, "Group", "Viewer"}))

	resp := resource.UpdateResponse{State: prior}
	r.Update(context.Background(), resource.UpdateRequest{Plan: tfsdk.Plan(plan), State: prior}, &resp)
	if !resp.Diagnostics.HasError() {
		t.Fatal("expected an error")
	}
	m, got := stateAccess(t, resp.State)
	// grp2 was added, grp1 kept its old role.
	if want := []string{me + "=Admin", grp1 + "=Viewer", grp2 + "=Viewer"}; !slices.Equal(got, want) {
		t.Errorf("state %v, want %v", got, want)
	}
	if m.OnDestroy.ValueString() != "keep" {
		t.Error("a failed update took the new settings")
	}
}

func TestStateAfterFailedDestroy(t *testing.T) {
	s := fake(t)
	s.Grant(wsID, fabrictest.Assignment(grp1, "Group", "Viewer"))
	s.Grant(wsID, fabrictest.Assignment(grp2, "Group", "Viewer"))
	s.Fail("DELETE", grp2, 500)
	r, empty := direct(t, s)
	prior := filled(t, empty, model(t, "remove", meAdmin, row{grp1, "Group", "Viewer"}, row{grp2, "Group", "Viewer"}))

	resp := resource.DeleteResponse{State: prior}
	r.Delete(context.Background(), resource.DeleteRequest{State: prior}, &resp)
	if !resp.Diagnostics.HasError() {
		t.Fatal("expected an error")
	}
	_, got := stateAccess(t, resp.State)
	if want := []string{me + "=Admin", grp2 + "=Viewer"}; !slices.Equal(got, want) {
		t.Errorf("state %v, want %v", got, want)
	}
}

// Without a usable identity nothing may be taken away.
func TestUnknownCaller(t *testing.T) {
	s := fake(t)
	s.CallerID = ""
	s.AddWorkspace(wsID, "sales", fabrictest.Assignment(me, "User", "Admin"), fabrictest.Assignment(grp1, "Group", "Viewer"))
	s.CallerGroups = []string{""}
	r, empty := direct(t, s)
	plan := filled(t, empty, model(t, "keep", meAdmin))

	resp := resource.CreateResponse{State: empty}
	r.Create(context.Background(), resource.CreateRequest{Plan: tfsdk.Plan(plan)}, &resp)
	if !resp.Diagnostics.HasError() || resp.Diagnostics[0].Summary() != "Cannot tell who is running Terraform" {
		t.Fatalf("diagnostics %v", resp.Diagnostics)
	}
	if len(s.Writes()) != 0 {
		t.Errorf("writes %v", s.Writes())
	}
}
