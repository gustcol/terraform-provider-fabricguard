// Package access holds the rules for changing who has access to a workspace.
// Every safety rule of the workspace access resource lives here.
package access

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/gustcol/terraform-provider-fabricguard/internal/fabric"
)

// Workspace roles.
const (
	Admin       = "Admin"
	Member      = "Member"
	Contributor = "Contributor"
	Viewer      = "Viewer"
)

var (
	// Roles lists the workspace roles from the most to the least powerful.
	Roles = []string{Admin, Member, Contributor, Viewer}
	// PrincipalTypes lists what can be given a role.
	PrincipalTypes = []string{"User", "Group", "ServicePrincipal", "ServicePrincipalProfile"}
)

// Entry is one line of an access list. An empty field means the value is not
// known yet, which happens during planning.
type Entry struct {
	PrincipalID   string
	PrincipalType string
	Role          string
}

// Check returns the reasons why a configured access list is not acceptable.
func Check(want []Entry, onlyGroups bool) []string {
	var problems []string
	seen := map[string]bool{}
	mayHaveAdmin := false
	for _, e := range want {
		if e.Role == Admin || e.Role == "" {
			mayHaveAdmin = true
		}
		if onlyGroups && e.PrincipalType == "User" {
			problems = append(problems, fmt.Sprintf("only_groups is true, but principal %s is a User. Add the user to a group and give the role to the group.", orUnknown(e.PrincipalID)))
		}
		if e.PrincipalID == "" {
			continue
		}
		if seen[e.PrincipalID] {
			problems = append(problems, fmt.Sprintf("principal %s is listed more than once. A principal has one role in a workspace.", e.PrincipalID))
		}
		seen[e.PrincipalID] = true
	}
	if !mayHaveAdmin {
		problems = append(problems, "the list has no Admin. A workspace needs at least one.")
	}
	return problems
}

func orUnknown(id string) string {
	if id == "" {
		return "(known after apply)"
	}
	return id
}

// Action is what an Op does.
type Action string

// The three kinds of change.
const (
	Add    Action = "add"
	Change Action = "change"
	Remove Action = "remove"
)

// Op is one call to the API.
type Op struct {
	Action        Action
	AssignmentID  string
	PrincipalID   string
	PrincipalType string
	From          string // role before, empty for Add
	To            string // role after, empty for Remove
}

func (o Op) String() string {
	switch o.Action {
	case Add:
		return fmt.Sprintf("add %s %s as %s", o.PrincipalType, o.PrincipalID, o.To)
	case Change:
		return fmt.Sprintf("change %s %s from %s to %s", o.PrincipalType, o.PrincipalID, o.From, o.To)
	default:
		return fmt.Sprintf("remove %s %s (%s)", o.PrincipalType, o.PrincipalID, o.From)
	}
}

// Takes reports whether the op removes access or lowers a role.
func (o Op) Takes() bool {
	return o.Action == Remove || o.Action == Change && rank(o.To) > rank(o.From)
}

// rank is 0 for Admin and grows as the role gets weaker.
func rank(role string) int {
	if i := slices.Index(Roles, role); i >= 0 {
		return i
	}
	return len(Roles)
}

// Changes returns the calls that turn current into want, in a safe order:
// additions and role changes come before removals, new admins come first,
// and anything that takes access from the caller comes last.
func Changes(current []fabric.RoleAssignment, want []Entry, caller string) ([]Op, error) {
	have := map[string]fabric.RoleAssignment{}
	for _, a := range current {
		have[a.Principal.ID] = a
	}
	var ops []Op
	wanted := map[string]bool{}
	for _, w := range want {
		wanted[w.PrincipalID] = true
		a, ok := have[w.PrincipalID]
		switch {
		case !ok:
			ops = append(ops, Op{Action: Add, PrincipalID: w.PrincipalID, PrincipalType: w.PrincipalType, To: w.Role})
		case a.Principal.Type != w.PrincipalType:
			return nil, fmt.Errorf("principal %s is a %s in the workspace but a %s in the configuration. Fix principal_type", w.PrincipalID, a.Principal.Type, w.PrincipalType)
		case a.Role != w.Role:
			ops = append(ops, Op{Action: Change, AssignmentID: a.ID, PrincipalID: w.PrincipalID, PrincipalType: w.PrincipalType, From: a.Role, To: w.Role})
		}
	}
	for _, a := range current {
		if !wanted[a.Principal.ID] {
			ops = append(ops, removal(a))
		}
	}
	order(ops, caller)
	return ops, nil
}

// Removals returns the calls that remove every assignment except the admins.
func Removals(current []fabric.RoleAssignment, caller string) []Op {
	var ops []Op
	for _, a := range current {
		if a.Role != Admin {
			ops = append(ops, removal(a))
		}
	}
	order(ops, caller)
	return ops
}

func removal(a fabric.RoleAssignment) Op {
	return Op{Action: Remove, AssignmentID: a.ID, PrincipalID: a.Principal.ID, PrincipalType: a.Principal.Type, From: a.Role}
}

func order(ops []Op, caller string) {
	phase := func(o Op) int {
		switch {
		case o.PrincipalID == caller && o.Takes():
			return 7
		case o.Action == Add && o.To == Admin:
			return 0
		case o.Action == Change && o.To == Admin:
			return 1
		case o.Action == Add:
			return 2
		case o.Action == Change && o.From != Admin:
			return 3
		case o.Action == Change:
			return 4
		case o.From != Admin:
			return 5
		default:
			return 6
		}
	}
	slices.SortFunc(ops, func(a, b Op) int {
		if d := phase(a) - phase(b); d != 0 {
			return d
		}
		return strings.Compare(a.PrincipalID, b.PrincipalID)
	})
}

// Self returns the op that takes access away from the caller, if there is one.
func Self(ops []Op, caller string) (Op, bool) {
	for _, o := range ops {
		if o.PrincipalID == caller && o.Takes() {
			return o, true
		}
	}
	return Op{}, false
}

// Writer changes role assignments. *fabric.Client implements it.
type Writer interface {
	AddRoleAssignment(ctx context.Context, workspaceID string, p fabric.Principal, role string) error
	UpdateRoleAssignment(ctx context.Context, workspaceID, assignmentID, role string) error
	DeleteRoleAssignment(ctx context.Context, workspaceID, assignmentID string) error
}

// Run applies ops one at a time and stops at the first error, so a failed
// addition is never followed by a removal. It returns the access list as far as
// it knows it, and how many ops worked.
func Run(ctx context.Context, w Writer, workspaceID string, current []fabric.RoleAssignment, ops []Op) ([]fabric.RoleAssignment, int, error) {
	now := slices.Clone(current)
	for done, o := range ops {
		i := slices.IndexFunc(now, func(a fabric.RoleAssignment) bool { return a.Principal.ID == o.PrincipalID })
		if i >= 0 && now[i].Role == Admin && o.Takes() && admins(now) < 2 {
			return now, done, fmt.Errorf("could not %s: it is the only Admin left", o)
		}

		var err error
		switch o.Action {
		case Add:
			p := fabric.Principal{ID: o.PrincipalID, Type: o.PrincipalType}
			if err = w.AddRoleAssignment(ctx, workspaceID, p, o.To); err == nil {
				now = append(now, fabric.RoleAssignment{ID: o.PrincipalID, Principal: p, Role: o.To})
			}
		case Change:
			if err = w.UpdateRoleAssignment(ctx, workspaceID, o.AssignmentID, o.To); err == nil && i >= 0 {
				now[i].Role = o.To
			}
		case Remove:
			err = w.DeleteRoleAssignment(ctx, workspaceID, o.AssignmentID)
			// Someone else removed it first, which is what we wanted.
			if fabric.HasCode(err, "PrincipalWithoutWorkspaceRolePermissions") {
				err = nil
			}
			if err == nil && i >= 0 {
				now = slices.Delete(now, i, i+1)
			}
		default:
			err = errors.New("unknown action")
		}
		if err != nil {
			return now, done, fmt.Errorf("could not %s: %w", o, err)
		}
	}
	return now, len(ops), nil
}

func admins(list []fabric.RoleAssignment) int {
	n := 0
	for _, a := range list {
		if a.Role == Admin {
			n++
		}
	}
	return n
}
