package fabric

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// Principal is a user, group or service principal as the API describes it.
type Principal struct {
	ID   string `json:"id"`
	Type string `json:"type"`
}

// RoleAssignment is one row of a workspace access list.
type RoleAssignment struct {
	ID        string    `json:"id"`
	Principal Principal `json:"principal"`
	Role      string    `json:"role"`
}

func rolePath(workspaceID string) string {
	return "/v1/workspaces/" + url.PathEscape(workspaceID) + "/roleAssignments"
}

// ListRoleAssignments needs the Member role or higher on the workspace.
func (c *Client) ListRoleAssignments(ctx context.Context, workspaceID string) ([]RoleAssignment, error) {
	all, err := list[RoleAssignment](ctx, c, rolePath(workspaceID), nil, "value")
	for i := range all {
		all[i].Principal.ID = strings.ToLower(all[i].Principal.ID)
	}
	return all, err
}

// AddRoleAssignment gives a principal a role it does not have yet.
func (c *Client) AddRoleAssignment(ctx context.Context, workspaceID string, p Principal, role string) error {
	return c.write(ctx, http.MethodPost, rolePath(workspaceID), map[string]any{"principal": p, "role": role})
}

// UpdateRoleAssignment changes the role of an existing assignment.
func (c *Client) UpdateRoleAssignment(ctx context.Context, workspaceID, assignmentID, role string) error {
	return c.write(ctx, http.MethodPatch, rolePath(workspaceID)+"/"+url.PathEscape(assignmentID), map[string]any{"role": role})
}

// DeleteRoleAssignment removes an assignment.
func (c *Client) DeleteRoleAssignment(ctx context.Context, workspaceID, assignmentID string) error {
	return c.write(ctx, http.MethodDelete, rolePath(workspaceID)+"/"+url.PathEscape(assignmentID), nil)
}

// Workspace is a workspace as the admin API describes it.
type Workspace struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	CapacityID string `json:"capacityId"`
}

// ListWorkspaces returns the active workspaces of the tenant, without personal
// ones. It needs a Fabric administrator or an allowed service principal. The
// API allows 200 calls an hour.
func (c *Client) ListWorkspaces(ctx context.Context) ([]Workspace, error) {
	q := url.Values{"type": {"Workspace"}, "state": {"Active"}}
	return list[Workspace](ctx, c, "/v1/admin/workspaces", q, "workspaces")
}

// ListWorkspaceAccess is the admin view of one workspace. The API allows 200
// calls an hour.
func (c *Client) ListWorkspaceAccess(ctx context.Context, workspaceID string) ([]RoleAssignment, error) {
	type detail struct {
		Principal Principal `json:"principal"`
		Access    struct {
			Role string `json:"workspaceRole"`
		} `json:"workspaceAccessDetails"`
	}
	path := "/v1/admin/workspaces/" + url.PathEscape(workspaceID) + "/users"
	details, err := list[detail](ctx, c, path, nil, "accessDetails")
	out := make([]RoleAssignment, 0, len(details))
	for _, d := range details {
		d.Principal.ID = strings.ToLower(d.Principal.ID)
		out = append(out, RoleAssignment{ID: d.Principal.ID, Principal: d.Principal, Role: d.Access.Role})
	}
	return out, err
}

// TenantSetting is one switch of the admin portal.
type TenantSetting struct {
	Name           string `json:"settingName"`
	Title          string `json:"title"`
	Enabled        bool   `json:"enabled"`
	EnabledGroups  []any  `json:"enabledSecurityGroups"`
	ExcludedGroups []any  `json:"excludedSecurityGroups"`
	Properties     []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"properties"`
}

// ListTenantSettings needs a Fabric administrator or an allowed service
// principal. The API allows 25 calls a minute.
func (c *Client) ListTenantSettings(ctx context.Context) ([]TenantSetting, error) {
	return list[TenantSetting](ctx, c, "/v1/admin/tenantsettings", nil, "value")
}
