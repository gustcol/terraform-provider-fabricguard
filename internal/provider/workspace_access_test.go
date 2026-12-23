package provider

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/gustcol/terraform-provider-fabricguard/internal/fabrictest"
)

func expectAction(action plancheck.ResourceActionType) resource.ConfigPlanChecks {
	return resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{plancheck.ExpectResourceAction(res, action)}}
}

func oneLine(text string) *regexp.Regexp {
	// Terraform wraps diagnostics, so allow any white space between words.
	words := strings.Fields(text)
	for i, w := range words {
		words[i] = regexp.QuoteMeta(w)
	}
	return regexp.MustCompile(strings.Join(words, `[\s│]+`))
}

func TestAccessDriftImportAndDestroyKeep(t *testing.T) {
	s := fake(t)
	cfg := config("", meAdmin, row{grp1, "Group", "Contributor"})

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(s),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(res, tfjsonpath.New("id"), knownvalue.StringExact(wsID)),
					statecheck.ExpectKnownValue(res, tfjsonpath.New("on_destroy"), knownvalue.StringExact("keep")),
					statecheck.ExpectKnownValue(res, tfjsonpath.New("access"), knownvalue.SetSizeExact(2)),
				},
			},
			// Someone adds an Admin by hand: plan must see it.
			{
				PreConfig: func() {
					wantAccess(t, s, me+"=Admin", grp1+"=Contributor")
					s.Grant(wsID, fabrictest.Assignment(grp2, "Group", "Admin"))
				},
				Config:             cfg,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			// Apply removes it, and the next plan is empty.
			{Config: cfg, ConfigPlanChecks: expectAction(plancheck.ResourceActionUpdate)},
			{
				PreConfig: func() { wantAccess(t, s, me+"=Admin", grp1+"=Contributor") },
				Config:    cfg,
				PlanOnly:  true,
			},
			{ResourceName: res, ImportState: true, ImportStateId: wsID, ImportStateVerify: true},
		},
	})
	// on_destroy defaults to keep.
	wantAccess(t, s, me+"=Admin", grp1+"=Contributor")
}

func TestAccessRoleChanges(t *testing.T) {
	s := fake(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(s),
		Steps: []resource.TestStep{
			{Config: config("", meAdmin, row{grp1, "Group", "Admin"}, row{grp2, "Group", "Viewer"})},
			{
				PreConfig: func() { s.ResetWrites() },
				Config:    config("", meAdmin, row{grp1, "Group", "Viewer"}, row{grp3, "Group", "Admin"}),
			},
		},
	})
	// New admin first, then the demotion, then the removal.
	want := []string{"POST " + grp3 + " Admin", "PATCH " + grp1 + " Viewer", "DELETE " + grp2}
	if got := s.Writes(); !slices.Equal(got, want) {
		t.Errorf("writes %v, want %v", got, want)
	}
}

func TestAccessPagesThrottlingAndLongRunning(t *testing.T) {
	s := fake(t)
	s.PageSize = 1
	s.LongRunning = true
	s.Grant(wsID, fabrictest.Assignment(grp3, "Group", "Member"))
	cfg := config("", meAdmin, row{grp1, "Group", "Viewer"}, row{grp2, "Group", "Viewer"})
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(s),
		Steps: []resource.TestStep{
			{PreConfig: func() { s.Throttle(3, "2") }, Config: cfg},
		},
	})
	wantAccess(t, s, me+"=Admin", grp1+"=Viewer", grp2+"=Viewer")
	if len(s.Sleeps()) < 3 {
		t.Error("the client did not wait when throttled")
	}
}

func TestAccessConfigRules(t *testing.T) {
	s := fake(t)
	step := func(cfg, message string) resource.TestStep {
		return resource.TestStep{Config: cfg, PlanOnly: true, ExpectError: oneLine(message)}
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(s),
		Steps: []resource.TestStep{
			step(config("", row{grp1, "Group", "Member"}), "has no Admin"),
			step(config("", meAdmin, row{me, "User", "Viewer"}), "listed more than once"),
			step(config("only_groups = true", row{grp1, "Group", "Admin"}, row{user1, "User", "Viewer"}), "only_groups is true"),
			step(config("", meAdmin, row{strings.ToUpper(grp1), "Group", "Viewer"}), "GUID in lowercase"),
			step(config("", meAdmin, row{grp1, "Team", "Viewer"}), "principal_type"),
			step(config("", meAdmin, row{grp1, "Group", "Owner"}), "role value must be one of"),
			step(config(`on_destroy = "purge"`, meAdmin), "on_destroy value must be one of"),
		},
	})
	if len(s.Writes()) != 0 {
		t.Errorf("writes %v", s.Writes())
	}
}

// Rules also hold for values only known during apply.
func TestAccessUnknownValues(t *testing.T) {
	s := fake(t)
	cfg := fmt.Sprintf(`
resource "terraform_data" "group" {
  input = %q
}
resource "fabricguard_workspace_access" "this" {
  workspace_id = %q
  only_groups  = false
  access = [
    { principal_id = %q, principal_type = "User", role = "Admin" },
    { principal_id = terraform_data.group.output, principal_type = "Group", role = "Viewer" },
  ]
}`, me, wsID, me)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(s),
		Steps:                    []resource.TestStep{{Config: cfg, ExpectError: oneLine("listed more than once")}},
	})
	if len(s.Writes()) != 0 {
		t.Errorf("writes %v", s.Writes())
	}
}

func TestAccessSelfRemoval(t *testing.T) {
	s := fake(t)
	s.Grant(wsID, fabrictest.Assignment(grp1, "Group", "Admin"))
	s.CallerGroups = []string{grp1}
	keep := config("", meAdmin, row{grp1, "Group", "Admin"})
	removed := config("", row{grp1, "Group", "Admin"})
	demoted := config("", row{grp1, "Group", "Admin"}, row{me, "User", "Member"})
	refused := oneLine("take away your own access")

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(s),
		Steps: []resource.TestStep{
			// Refused on the first apply, before anything changes.
			{Config: removed, ExpectError: refused},
			{Config: keep},
			{Config: removed, ExpectError: refused},
			{Config: demoted, ExpectError: refused},
			{
				PreConfig:        func() { wantAccess(t, s, me+"=Admin", grp1+"=Admin") },
				Config:           config("allow_self_removal = true", row{grp1, "Group", "Admin"}),
				ConfigPlanChecks: expectAction(plancheck.ResourceActionUpdate),
			},
		},
	})
	wantAccess(t, s, grp1+"=Admin")
}

func TestAccessCannotRemoveLastAdminBySwap(t *testing.T) {
	// The only admin is replaced: the new one is added before the old one goes.
	s := fake(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(s),
		Steps: []resource.TestStep{
			{
				PreConfig: func() {
					s.Grant(wsID, fabrictest.Assignment(grp2, "Group", "Admin"))
					s.CallerGroups = []string{grp1}
				},
				Config: config("allow_self_removal = true", row{grp1, "Group", "Admin"}),
			},
		},
	})
	writes := s.Writes()
	if len(writes) != 3 || writes[0] != "POST "+grp1+" Admin" || writes[2] != "DELETE "+me {
		t.Errorf("writes %v", writes)
	}
}

func TestAccessPartialFailure(t *testing.T) {
	s := fake(t)
	s.Grant(wsID, fabrictest.Assignment(grp3, "Group", "Viewer"))
	cfg := config(`on_destroy = "remove"`, meAdmin, row{grp3, "Group", "Viewer"}, row{grp1, "Group", "Viewer"}, row{grp2, "Group", "Viewer"})
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(s),
		Steps: []resource.TestStep{
			{
				PreConfig:   func() { s.Fail("POST", grp2, 500) },
				Config:      cfg,
				ExpectError: oneLine("Apply stopped part way"),
			},
			// The half made resource is replaced. That must not remove anyone,
			// even with on_destroy = "remove".
			{
				PreConfig: func() {
					wantAccess(t, s, me+"=Admin", grp1+"=Viewer", grp3+"=Viewer")
					s.Heal()
					s.ResetWrites()
				},
				Config:           cfg,
				ConfigPlanChecks: expectAction(plancheck.ResourceActionDestroyBeforeCreate),
			},
			{
				PreConfig: func() {
					if got := s.Writes(); !slices.Equal(got, []string{"POST " + grp2 + " Viewer"}) {
						t.Errorf("writes %v", got)
					}
					s.ResetWrites()
				},
				Config:   cfg,
				PlanOnly: true,
			},
		},
	})
	// The final destroy of a finished resource does remove.
	wantAccess(t, s, me+"=Admin")
}

func TestAccessDestroyRemoveKeepsAdmins(t *testing.T) {
	s := fake(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(s),
		Steps: []resource.TestStep{
			{Config: config(`on_destroy = "remove"`, meAdmin, row{grp1, "Group", "Admin"}, row{grp2, "Group", "Member"}, row{user1, "User", "Viewer"})},
		},
	})
	wantAccess(t, s, me+"=Admin", grp1+"=Admin")
}

func TestAccessDestroyRemoveRefusesSelf(t *testing.T) {
	s := fake(t)
	s.CallerGroups = []string{grp1}
	cfg := config(`on_destroy = "remove"`, row{grp1, "Group", "Admin"}, row{me, "User", "Member"})
	s.AddWorkspace(wsID, "sales", fabrictest.Assignment(grp1, "Group", "Admin"), fabrictest.Assignment(me, "User", "Member"))
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(s),
		Steps: []resource.TestStep{
			{Config: cfg},
			{Config: cfg, Destroy: true, ExpectError: oneLine("take away your own access")},
			// Allow it so that the test can clean up.
			{Config: config(`on_destroy = "remove"
  allow_self_removal = true`, row{grp1, "Group", "Admin"}, row{me, "User", "Member"})},
		},
	})
	wantAccess(t, s, grp1+"=Admin")
}

func TestAccessTypeMismatch(t *testing.T) {
	s := fake(t)
	s.Grant(wsID, fabrictest.Assignment(user1, "User", "Viewer"))
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(s),
		Steps: []resource.TestStep{
			{Config: config("", meAdmin, row{user1, "Group", "Viewer"}), ExpectError: oneLine("is a User in the workspace")},
		},
	})
}

func TestAccessWorkspaceDeleted(t *testing.T) {
	s := fake(t)
	cfg := config("", meAdmin)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(s),
		Steps: []resource.TestStep{
			{Config: cfg},
			{
				PreConfig:          func() { s.DeleteWorkspace(wsID) },
				Config:             cfg,
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
		},
	})
}
