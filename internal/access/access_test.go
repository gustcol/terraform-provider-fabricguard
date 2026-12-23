package access

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/gustcol/terraform-provider-fabricguard/internal/fabric"
	"github.com/gustcol/terraform-provider-fabricguard/internal/fabrictest"
)

func TestCheck(t *testing.T) {
	admin := Entry{"a", "Group", Admin}
	for name, tc := range map[string]struct {
		want       []Entry
		onlyGroups bool
		problem    string
	}{
		"fine":                {[]Entry{admin, {"b", "User", Viewer}}, false, ""},
		"no admin":            {[]Entry{{"a", "Group", Member}}, false, "no Admin"},
		"empty":               {nil, false, "no Admin"},
		"duplicate":           {[]Entry{admin, {"a", "Group", Viewer}}, false, "more than once"},
		"user with groups":    {[]Entry{admin, {"b", "User", Viewer}}, true, "only_groups"},
		"groups only":         {[]Entry{admin, {"s", "ServicePrincipal", Member}}, true, ""},
		"unknown role":        {[]Entry{{"a", "Group", ""}}, false, ""},
		"unknown ids":         {[]Entry{{"", "Group", Admin}, {"", "Group", Viewer}}, false, ""},
		"unknown id and user": {[]Entry{{"", "User", Admin}}, true, "only_groups"},
	} {
		got := strings.Join(Check(tc.want, tc.onlyGroups), " ")
		if tc.problem == "" && got != "" || !strings.Contains(got, tc.problem) {
			t.Errorf("%s: got %q, want %q", name, got, tc.problem)
		}
	}
}

func current() []fabric.RoleAssignment {
	return []fabric.RoleAssignment{
		fabrictest.Assignment("me", "User", Admin),
		fabrictest.Assignment("old-admin", "Group", Admin),
		fabrictest.Assignment("demoted", "Group", Admin),
		fabrictest.Assignment("raised", "Group", Viewer),
		fabrictest.Assignment("lowered", "Group", Member),
		fabrictest.Assignment("gone", "User", Viewer),
		fabrictest.Assignment("same", "Group", Viewer),
	}
}

func principals(ops []Op) []string {
	var out []string
	for _, o := range ops {
		out = append(out, o.PrincipalID)
	}
	return out
}

func TestChangesOrder(t *testing.T) {
	want := []Entry{
		{"me", "User", Contributor},
		{"demoted", "Group", Viewer},
		{"raised", "Group", Admin},
		{"lowered", "Group", Viewer},
		{"same", "Group", Viewer},
		{"new-viewer", "Group", Viewer},
		{"new-admin", "Group", Admin},
	}
	ops, err := Changes(current(), want, "me")
	if err != nil {
		t.Fatal(err)
	}
	got := principals(ops)
	// Additions and changes, then removals, then what takes access from me.
	expect := []string{"new-admin", "raised", "new-viewer", "lowered", "demoted", "gone", "old-admin", "me"}
	if !slices.Equal(got, expect) {
		t.Fatalf("order %v, want %v", got, expect)
	}
	if op, ok := Self(ops, "me"); !ok || op.Action != Change {
		t.Fatalf("self demotion not found: %v", op)
	}
}

func TestSelf(t *testing.T) {
	for name, tc := range map[string]struct {
		want []Entry
		hit  bool
	}{
		"kept":    {[]Entry{{"me", "User", Admin}}, false},
		"removed": {[]Entry{{"x", "Group", Admin}}, true},
		"demoted": {[]Entry{{"me", "User", Member}, {"x", "Group", Admin}}, true},
	} {
		ops, err := Changes([]fabric.RoleAssignment{fabrictest.Assignment("me", "User", Admin)}, tc.want, "me")
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := Self(ops, "me"); ok != tc.hit {
			t.Errorf("%s: got %v", name, ok)
		}
	}
	// A stronger role is not a loss.
	ops, err := Changes([]fabric.RoleAssignment{fabrictest.Assignment("me", "User", Viewer)}, []Entry{{"me", "User", Admin}}, "me")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := Self(ops, "me"); ok {
		t.Error("a promotion was reported as a loss")
	}
}

func TestChangesTypeMismatch(t *testing.T) {
	_, err := Changes(current(), []Entry{{"gone", "Group", Admin}}, "me")
	if err == nil || !strings.Contains(err.Error(), "is a User") {
		t.Fatalf("got %v", err)
	}
}

func TestRemovalsKeepAdmins(t *testing.T) {
	ops := Removals(current(), "me")
	for _, o := range ops {
		if o.From == Admin || o.Action != Remove {
			t.Fatalf("unexpected %s", o)
		}
	}
	if len(ops) != 4 {
		t.Fatalf("got %v", ops)
	}
}

type recorder struct {
	calls  []string
	failOn string
	err    error
}

func (r *recorder) do(verb, id string) error {
	if id == r.failOn {
		return r.err
	}
	r.calls = append(r.calls, verb+" "+id)
	return nil
}

func (r *recorder) AddRoleAssignment(_ context.Context, _ string, p fabric.Principal, _ string) error {
	return r.do("add", p.ID)
}

func (r *recorder) UpdateRoleAssignment(_ context.Context, _, id, _ string) error {
	return r.do("change", id)
}

func (r *recorder) DeleteRoleAssignment(_ context.Context, _, id string) error {
	return r.do("remove", id)
}

func TestRunStopsAtFirstError(t *testing.T) {
	have := []fabric.RoleAssignment{fabrictest.Assignment("me", "User", Admin), fabrictest.Assignment("gone", "User", Viewer)}
	ops, err := Changes(have, []Entry{{"me", "User", Admin}, {"a", "Group", Viewer}, {"b", "Group", Viewer}}, "me")
	if err != nil {
		t.Fatal(err)
	}
	w := &recorder{failOn: "b", err: errors.New("boom")}
	now, done, err := Run(context.Background(), w, "ws", have, ops)
	if err == nil || done != 1 {
		t.Fatalf("done=%d err=%v", done, err)
	}
	// The failed addition is not followed by the removal.
	if !slices.Equal(w.calls, []string{"add a"}) {
		t.Fatalf("calls %v", w.calls)
	}
	if len(now) != 3 {
		t.Fatalf("tracked list %v", now)
	}
}

func TestRunNeverRemovesLastAdmin(t *testing.T) {
	have := []fabric.RoleAssignment{fabrictest.Assignment("me", "User", Admin), fabrictest.Assignment("v", "User", Viewer)}
	for _, op := range []Op{
		{Action: Remove, AssignmentID: "me", PrincipalID: "me", From: Admin},
		{Action: Change, AssignmentID: "me", PrincipalID: "me", From: Admin, To: Viewer},
	} {
		w := &recorder{}
		_, _, err := Run(context.Background(), w, "ws", have, []Op{op})
		if err == nil || !strings.Contains(err.Error(), "only Admin") || len(w.calls) != 0 {
			t.Fatalf("%s: err=%v calls=%v", op, err, w.calls)
		}
	}
}

func TestRunRemoveAlreadyGone(t *testing.T) {
	have := []fabric.RoleAssignment{fabrictest.Assignment("me", "User", Admin), fabrictest.Assignment("v", "User", Viewer)}
	w := &recorder{failOn: "v", err: &fabric.APIError{Status: 400, Code: "PrincipalWithoutWorkspaceRolePermissions"}}
	now, _, err := Run(context.Background(), w, "ws", have, Removals(have, "me"))
	if err != nil || len(now) != 1 {
		t.Fatalf("now=%v err=%v", now, err)
	}
}
