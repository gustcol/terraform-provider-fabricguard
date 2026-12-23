package provider

// Acceptance tests run against a real tenant. They create and delete
// workspaces named ws-guard-acc-*, without a capacity, and read tenant wide
// data through the admin API. See CONTRIBUTING.md.

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/gustcol/terraform-provider-fabricguard/internal/fabric"
)

type lab struct {
	client         *fabric.Client
	caller         fabric.Identity
	groupA, groupB string
	name           string
}

func newLab(t *testing.T) *lab {
	t.Helper()
	if os.Getenv("TF_ACC") == "" {
		t.Skip("set TF_ACC to run acceptance tests")
	}
	l := &lab{
		groupA: os.Getenv("FABRICGUARD_ACC_GROUP_A"),
		groupB: os.Getenv("FABRICGUARD_ACC_GROUP_B"),
		name:   fmt.Sprintf("ws-guard-acc-%d", time.Now().UnixNano()),
	}
	if os.Getenv("FABRIC_TENANT_ID") == "" || l.groupA == "" || l.groupB == "" {
		t.Fatal("acceptance tests need FABRIC_TENANT_ID, FABRICGUARD_ACC_GROUP_A and FABRICGUARD_ACC_GROUP_B")
	}
	p := &fabricguardProvider{version: "acc"}
	client, err := p.client(providerModel{})
	if err != nil {
		t.Fatal(err)
	}
	l.client = client
	if l.caller, err = client.Caller(context.Background()); err != nil {
		t.Fatal(err)
	}
	return l
}

func (l *lab) config(access string) string {
	base := fmt.Sprintf(`
provider "fabric" {}

resource "fabric_workspace" "this" {
  display_name = %q
}
`, l.name)
	if access == "" {
		return base
	}
	return base + access
}

func (l *lab) access(extra string, lines ...string) string {
	var body string
	for _, line := range lines {
		body += "    " + line + ",\n"
	}
	return fmt.Sprintf(`
resource "fabricguard_workspace_access" "this" {
  workspace_id = fabric_workspace.this.id
  %s
  access = [
%s  ]
}
`, extra, body)
}

func entry(id, kind, role string) string {
	return fmt.Sprintf("{ principal_id = %q, principal_type = %q, role = %q }", id, kind, role)
}

func (l *lab) admin() string { return entry(l.caller.ObjectID, l.caller.Type, "Admin") }

// roles reads the workspace from the API, outside Terraform state.
func (l *lab) roles(id string) ([]string, error) {
	list, err := l.client.ListRoleAssignments(context.Background(), id)
	var out []string
	for _, a := range list {
		out = append(out, a.Principal.ID+"="+a.Role)
	}
	slices.Sort(out)
	return out, err
}

func (l *lab) expectRoles(id *string, want ...string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources["fabric_workspace.this"]
		if !ok {
			return fmt.Errorf("workspace is not in state")
		}
		*id = rs.Primary.ID
		got, err := l.roles(*id)
		if err != nil {
			return err
		}
		slices.Sort(want)
		if !slices.Equal(got, want) {
			return fmt.Errorf("roles in Fabric are %v, want %v", got, want)
		}
		return nil
	}
}

func accCase(steps ...resource.TestStep) resource.TestCase {
	return resource.TestCase{
		ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){
			"fabricguard": providerserver.NewProtocol6WithError(New("acc")()),
		},
		ExternalProviders: map[string]resource.ExternalProvider{
			"fabric": {Source: "microsoft/fabric", VersionConstraint: "1.16.0"},
		},
		Steps: steps,
	}
}

// The main claim: an Admin added outside Terraform shows in plan and is removed.
func TestAccDrift(t *testing.T) {
	l := newLab(t)
	var id string
	cfg := l.config(l.access("", l.admin(), entry(l.groupA, "Group", "Contributor")))
	remove := l.config(l.access(`on_destroy = "remove"`, l.admin(), entry(l.groupA, "Group", "Contributor")))
	want := []string{l.caller.ObjectID + "=Admin", l.groupA + "=Contributor"}

	resource.Test(t, accCase(
		resource.TestStep{Config: cfg, Check: l.expectRoles(&id, want...)},
		resource.TestStep{
			PreConfig: func() {
				err := l.client.AddRoleAssignment(context.Background(), id, fabric.Principal{ID: l.groupB, Type: "Group"}, "Admin")
				if err != nil {
					t.Fatal(err)
				}
			},
			Config:             cfg,
			PlanOnly:           true,
			ExpectNonEmptyPlan: true,
		},
		resource.TestStep{
			Config: cfg,
			ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
				plancheck.ExpectResourceAction(res, plancheck.ResourceActionUpdate),
			}},
			Check: l.expectRoles(&id, want...),
		},
		resource.TestStep{Config: cfg, PlanOnly: true},
		resource.TestStep{
			ResourceName: res, ImportState: true, ImportStateVerify: true,
			ImportStateIdFunc: func(*terraform.State) (string, error) { return id, nil },
		},
		// on_destroy = "remove" takes everyone but the Admins.
		resource.TestStep{Config: remove, Check: l.expectRoles(&id, want...)},
		resource.TestStep{Config: l.config(""), Check: l.expectRoles(&id, l.caller.ObjectID+"=Admin")},
	))
}

func TestAccSafety(t *testing.T) {
	l := newLab(t)
	var id string
	start := l.config("")
	keep := l.config(l.access("", l.admin(), entry(l.groupA, "Group", "Admin")))
	resource.Test(t, accCase(
		resource.TestStep{Config: start},
		// The caller created the workspace, so leaving it out is refused.
		resource.TestStep{
			Config:      l.config(l.access("", entry(l.groupA, "Group", "Admin"))),
			ExpectError: oneLine("take away your own access"),
		},
		resource.TestStep{
			Config:      l.config(l.access("", entry(l.caller.ObjectID, l.caller.Type, "Viewer"), entry(l.groupA, "Group", "Admin"))),
			ExpectError: oneLine("take away your own access"),
		},
		// A group declared as a user is refused by Fabric.
		resource.TestStep{
			Config:      l.config(l.access("", l.admin(), entry(l.groupA, "User", "Viewer"))),
			ExpectError: oneLine("PrincipalNotFound"),
		},
		resource.TestStep{Config: start, Check: l.expectRoles(&id, l.caller.ObjectID+"=Admin")},
		// A failure after a change leaves the real list in state, and nothing
		// is removed because the addition that failed comes first.
		resource.TestStep{
			Config: l.config(l.access("", l.admin(), entry(l.groupA, "Group", "Viewer"),
				entry("ffffffff-ffff-ffff-ffff-ffffffffffff", "Group", "Viewer"))),
			ExpectError: oneLine("Apply stopped part way"),
		},
		resource.TestStep{Config: keep, Check: l.expectRoles(&id, l.caller.ObjectID+"=Admin", l.groupA+"=Admin")},
		// Default on_destroy leaves everything.
		resource.TestStep{Config: start, Check: l.expectRoles(&id, l.caller.ObjectID+"=Admin", l.groupA+"=Admin")},
	))
}

func TestAccDataSources(t *testing.T) {
	l := newLab(t)
	const review = "data.fabricguard_access_review.lab"
	const posture = "data.fabricguard_tenant_posture.lab"
	cfg := l.config(l.access("", l.admin()) + fmt.Sprintf(`
data "fabricguard_access_review" "lab" {
  name_regex = "^%s$"
  depends_on = [fabricguard_workspace_access.this]
}

data "fabricguard_tenant_posture" "lab" {}
`, l.name))

	resource.Test(t, accCase(
		resource.TestStep{Config: l.config(l.access("", l.admin()))},
		resource.TestStep{
			// The admin API can lag behind a new workspace.
			PreConfig: func() { time.Sleep(20 * time.Second) },
			Config:    cfg,
			ConfigStateChecks: []statecheck.StateCheck{
				statecheck.ExpectKnownValue(review, tfjsonpath.New("workspaces"), knownvalue.ListSizeExact(1)),
				statecheck.ExpectKnownValue(review, tfjsonpath.New("findings"), knownvalue.ListSizeExact(map[string]int{"User": 2, "ServicePrincipal": 1}[l.caller.Type])),
				statecheck.ExpectKnownValue(posture, tfjsonpath.New("missing_settings"), knownvalue.ListSizeExact(0)),
				statecheck.ExpectKnownValue(posture, tfjsonpath.New("checked_settings"), knownvalue.ListSizeExact(len(baseline))),
			},
		},
	))
}
