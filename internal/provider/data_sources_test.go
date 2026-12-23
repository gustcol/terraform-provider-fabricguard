package provider

import (
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"

	"github.com/gustcol/terraform-provider-fabricguard/internal/fabrictest"
)

func tenant(t *testing.T) *fabrictest.Server {
	s := fake(t)
	s.PageSize = 2
	s.AddWorkspace("1", "prod-sales",
		fabrictest.Assignment(grp1, "Group", "Admin"),
		fabrictest.Assignment(grp2, "Group", "Viewer"))
	s.AddWorkspace("2", "prod-people",
		fabrictest.Assignment(user1, "User", "Admin"),
		fabrictest.Assignment(me, "User", "Member"))
	s.AddWorkspace("3", "dev-busy",
		fabrictest.Assignment(grp1, "Group", "Admin"),
		fabrictest.Assignment(grp2, "Group", "Admin"),
		fabrictest.Assignment(grp3, "ServicePrincipal", "Admin"))
	s.DeleteWorkspace(wsID)
	return s
}

func object(values map[string]string) knownvalue.Check {
	checks := map[string]knownvalue.Check{}
	for k, v := range values {
		checks[k] = knownvalue.StringExact(v)
	}
	return knownvalue.ObjectPartial(checks)
}

func TestAccessReview(t *testing.T) {
	s := tenant(t)
	const name = "data.fabricguard_access_review.all"
	finding := func(code, workspace string) knownvalue.Check {
		return object(map[string]string{"code": code, "workspace_name": workspace})
	}
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(s),
		Steps: []resource.TestStep{
			{
				Config: `data "fabricguard_access_review" "all" {
  max_admins = 2
}`,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(name, tfjsonpath.New("workspaces"), knownvalue.ListSizeExact(3)),
					statecheck.ExpectKnownValue(name, tfjsonpath.New("findings"), knownvalue.ListExact([]knownvalue.Check{
						finding("too_many_admins", "dev-busy"),
						finding("direct_user", "prod-people"),
						finding("direct_user", "prod-people"),
						finding("no_group_admin", "prod-people"),
					})),
				},
			},
			{
				Config: `data "fabricguard_access_review" "all" {
  name_regex = "^prod-sales$"
}`,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(name, tfjsonpath.New("workspaces"), knownvalue.ListSizeExact(1)),
					statecheck.ExpectKnownValue(name, tfjsonpath.New("findings"), knownvalue.ListSizeExact(0)),
				},
			},
			{
				Config: `data "fabricguard_access_review" "all" {
  max_workspaces = 2
}`,
				ExpectError: oneLine("3 workspaces match"),
			},
			{
				Config:      `data "fabricguard_access_review" "all" { name_regex = "(" }`,
				ExpectError: oneLine("Invalid regular expression"),
			},
			{
				PreConfig:   func() { s.AdminDenied = true },
				Config:      `data "fabricguard_access_review" "all" {}`,
				ExpectError: oneLine("needs a Fabric administrator"),
			},
		},
	})
	if len(s.Writes()) != 0 {
		t.Errorf("writes %v", s.Writes())
	}
}

func TestTenantPosture(t *testing.T) {
	s := fake(t)
	s.PageSize = 2
	group := []map[string]any{{"graphId": grp1, "name": "g"}}
	s.Settings = []map[string]any{
		{"settingName": "PublishToWeb", "title": "Publish to web", "enabled": true,
			"properties": []map[string]any{{"name": "CreateP2w", "value": "false", "type": "Boolean"}}},
		{"settingName": "ShareLinkToEntireOrg", "title": "Links", "enabled": true, "enabledSecurityGroups": group},
		{"settingName": "ExternalSharingV2", "title": "Invite", "enabled": false},
		{"settingName": "ElevatedGuestsTenant", "title": "Guests", "enabled": true, "excludedSecurityGroups": group},
		{"settingName": "ExportToExcelSetting", "title": "Excel", "enabled": true},
	}
	const name = "data.fabricguard_tenant_posture.this"
	setting := func(n string) knownvalue.Check { return object(map[string]string{"setting_name": n}) }
	missing := len(baseline) - 4

	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: factories(s),
		Steps: []resource.TestStep{
			{
				Config: `data "fabricguard_tenant_posture" "this" {}`,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(name, tfjsonpath.New("findings"), knownvalue.ListExact([]knownvalue.Check{
						setting("ElevatedGuestsTenant"), setting("PublishToWeb"),
					})),
					statecheck.ExpectKnownValue(name, tfjsonpath.New("findings").AtSliceIndex(0).AtMapKey("excluded_group_count"), knownvalue.Int64Exact(1)),
					statecheck.ExpectKnownValue(name, tfjsonpath.New("findings").AtSliceIndex(1).AtMapKey("properties").AtMapKey("CreateP2w"), knownvalue.StringExact("false")),
					statecheck.ExpectKnownValue(name, tfjsonpath.New("missing_settings"), knownvalue.ListSizeExact(missing)),
				},
			},
			{
				Config: `data "fabricguard_tenant_posture" "this" {
  additional_settings = ["ExportToExcelSetting", "NoSuchSetting"]
  ignored_settings    = ["PublishToWeb"]
}`,
				ConfigStateChecks: []statecheck.StateCheck{
					statecheck.ExpectKnownValue(name, tfjsonpath.New("findings"), knownvalue.ListExact([]knownvalue.Check{
						setting("ElevatedGuestsTenant"), setting("ExportToExcelSetting"),
					})),
					statecheck.ExpectKnownValue(name, tfjsonpath.New("missing_settings"), knownvalue.ListSizeExact(missing+1)),
				},
			},
		},
	})
}

func TestBaselineIsWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, b := range baseline {
		if seen[b.name] || b.reason == "" || !strings.HasPrefix(b.url, "https://learn.microsoft.com/") {
			t.Errorf("bad baseline entry %+v", b)
		}
		seen[b.name] = true
	}
}
