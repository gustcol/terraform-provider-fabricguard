package provider

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"

	"github.com/gustcol/terraform-provider-fabricguard/internal/fabrictest"
)

const (
	wsID  = "11111111-0000-0000-0000-000000000000"
	me    = "aaaaaaaa-0000-0000-0000-000000000001"
	grp1  = "bbbbbbbb-0000-0000-0000-000000000001"
	grp2  = "bbbbbbbb-0000-0000-0000-000000000002"
	grp3  = "bbbbbbbb-0000-0000-0000-000000000003"
	user1 = "dddddddd-0000-0000-0000-000000000001"

	res = "fabricguard_workspace_access.this"
)

func factories(s *fabrictest.Server) map[string]func() (tfprotov6.ProviderServer, error) {
	return map[string]func() (tfprotov6.ProviderServer, error){
		"fabricguard": providerserver.NewProtocol6WithError(&fabricguardProvider{version: "test", testClient: s.Client}),
	}
}

// fake returns a tenant with one workspace where the caller is the only Admin.
func fake(t *testing.T) *fabrictest.Server {
	t.Helper()
	t.Setenv("CHECKPOINT_DISABLE", "1")
	s := fabrictest.New(t)
	s.AddWorkspace(wsID, "sales", fabrictest.Assignment(me, "User", "Admin"))
	return s
}

type row struct{ id, kind, role string }

var meAdmin = row{me, "User", "Admin"}

func config(extra string, rows ...row) string {
	var b strings.Builder
	for _, r := range rows {
		fmt.Fprintf(&b, "    { principal_id = %q, principal_type = %q, role = %q },\n", r.id, r.kind, r.role)
	}
	return fmt.Sprintf(`
resource "fabricguard_workspace_access" "this" {
  workspace_id = %q
  %s
  access = [
%s  ]
}
`, wsID, extra, b.String())
}

func wantAccess(t *testing.T, s *fabrictest.Server, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := s.Access(wsID); !slices.Equal(got, want) {
		t.Errorf("workspace access\n got %v\nwant %v", got, want)
	}
}
