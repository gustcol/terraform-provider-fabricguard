package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"

	"github.com/gustcol/terraform-provider-fabricguard/internal/fabrictest"
)

func warnings(d diag.Diagnostics) string {
	var out []string
	for _, w := range d.Warnings() {
		out = append(out, w.Summary()+": "+w.Detail())
	}
	return strings.Join(out, "\n")
}

// The plan diff cannot show access that exists before the first apply, so a
// warning has to.
func TestPlanWarnsWhatAdoptionRemoves(t *testing.T) {
	s := fake(t)
	s.Grant(wsID, fabrictest.Assignment(grp2, "Group", "Admin"))
	s.CallerGroups = []string{grp2}
	r, empty := direct(t, s)
	plan := tfsdk.Plan(filled(t, empty, model(t, "keep", meAdmin)))

	resp := resource.ModifyPlanResponse{Plan: plan}
	r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{State: empty, Plan: plan}, &resp)
	got := warnings(resp.Diagnostics)
	if resp.Diagnostics.HasError() || !strings.Contains(got, "remove Group "+grp2+" (Admin)") {
		t.Fatalf("diagnostics %v\n%s", resp.Diagnostics, got)
	}
	if len(s.Writes()) != 0 {
		t.Errorf("planning changed something: %v", s.Writes())
	}
}

func TestPlanWarnsAboutGroups(t *testing.T) {
	s := fake(t)
	// The caller is Admin only through a group.
	s.AddWorkspace(wsID, "sales", fabrictest.Assignment(grp1, "Group", "Admin"), fabrictest.Assignment(grp2, "Group", "Admin"))
	r, empty := direct(t, s)
	prior := filled(t, empty, model(t, "keep", row{grp1, "Group", "Admin"}, row{grp2, "Group", "Admin"}))
	plan := tfsdk.Plan(filled(t, empty, model(t, "keep", row{grp1, "Group", "Admin"})))

	resp := resource.ModifyPlanResponse{Plan: plan}
	r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{State: prior, Plan: plan}, &resp)
	got := warnings(resp.Diagnostics)
	if resp.Diagnostics.HasError() || !strings.Contains(got, "may come from one of these groups") || !strings.Contains(got, grp2) {
		t.Fatalf("diagnostics %v\n%s", resp.Diagnostics, got)
	}
}

func TestPlanSaysWhatDestroyDoes(t *testing.T) {
	s := fake(t)
	s.Grant(wsID, fabrictest.Assignment(grp1, "Group", "Viewer"))
	r, empty := direct(t, s)
	destroy := tfsdk.Plan(empty)

	for onDestroy, want := range map[string]string{
		"keep":   "Access stays in the workspace",
		"remove": "destroy removes 1 assignments",
	} {
		prior := filled(t, empty, model(t, onDestroy, meAdmin, row{grp1, "Group", "Viewer"}))
		resp := resource.ModifyPlanResponse{Plan: destroy}
		r.ModifyPlan(context.Background(), resource.ModifyPlanRequest{State: prior, Plan: destroy}, &resp)
		if got := warnings(resp.Diagnostics); !strings.Contains(got, want) {
			t.Errorf("%s: %s", onDestroy, got)
		}
	}
}
