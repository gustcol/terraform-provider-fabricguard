// Package fabrictest is an in memory stand in for the Fabric API, used by
// tests. Status codes and error codes follow what the real service returns.
package fabrictest

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"

	"github.com/gustcol/terraform-provider-fabricguard/internal/fabric"
)

// Workspace is one workspace of the fake tenant.
type Workspace struct {
	ID         string
	Name       string
	CapacityID string
	Access     []fabric.RoleAssignment
}

// Server is the fake service. Set the fields before the first request, or use
// the methods, which lock.
type Server struct {
	// PageSize splits lists into pages. Zero means one page.
	PageSize int
	// LongRunning makes writes answer 202 and finish through an operation.
	LongRunning bool
	// CallerID is the object ID in the token.
	CallerID string
	// CallerGroups are groups the caller belongs to.
	CallerGroups []string
	// Directory maps a principal ID to its type. When it is not nil, adding a
	// principal that is missing or of another type fails.
	Directory map[string]string
	// Settings is what the tenant settings API returns.
	Settings []map[string]any
	// AdminDenied makes the admin APIs answer 403.
	AdminDenied bool

	server *httptest.Server

	mu         sync.Mutex
	workspaces []*Workspace
	writes     []string
	throttle   int
	retryAfter string
	failures   map[string]int
	operations map[string]int
	sleeps     []time.Duration
	requests   []string
}

// New starts a TLS server that stops with the test.
func New(t testing.TB) *Server {
	s := &Server{
		CallerID:   "aaaaaaaa-0000-0000-0000-000000000001",
		failures:   map[string]int{},
		operations: map[string]int{},
		retryAfter: "7",
	}
	s.server = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.server.Close)
	return s
}

// URL is the base address of the fake.
func (s *Server) URL() string { return s.server.URL }

// Client returns a client that talks to the fake and does not really sleep.
func (s *Server) Client() (*fabric.Client, error) {
	return fabric.New(Credential(s.CallerID, "user"), fabric.Options{
		Endpoint:  s.server.URL,
		Transport: s.server.Client().Transport,
		Sleep: func(_ context.Context, d time.Duration) error {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.sleeps = append(s.sleeps, d)
			return nil
		},
	})
}

type credential string

func (c credential) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: string(c), ExpiresOn: time.Now().Add(time.Hour)}, nil
}

// Credential returns an unsigned token with the given oid and idtyp claims.
func Credential(objectID, idType string) azcore.TokenCredential {
	claims, _ := json.Marshal(map[string]string{"oid": objectID, "idtyp": idType})
	return credential("e30." + base64.RawURLEncoding.EncodeToString(claims) + ".sig")
}

// Assignment builds a role assignment.
func Assignment(id, principalType, role string) fabric.RoleAssignment {
	return fabric.RoleAssignment{ID: id, Principal: fabric.Principal{ID: id, Type: principalType}, Role: role}
}

// AddWorkspace creates or replaces a workspace.
func (s *Server) AddWorkspace(id, name string, access ...fabric.RoleAssignment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workspaces = slices.DeleteFunc(s.workspaces, func(w *Workspace) bool { return w.ID == id })
	s.workspaces = append(s.workspaces, &Workspace{ID: id, Name: name, CapacityID: "cccccccc-0000-0000-0000-000000000000", Access: access})
}

// DeleteWorkspace removes a workspace.
func (s *Server) DeleteWorkspace(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.workspaces = slices.DeleteFunc(s.workspaces, func(w *Workspace) bool { return w.ID == id })
}

// Grant adds an assignment the way a person would in the portal.
func (s *Server) Grant(workspaceID string, a fabric.RoleAssignment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w := s.find(workspaceID); w != nil {
		w.Access = append(w.Access, a)
	}
}

// Access returns the roles of a workspace as "principal=role", sorted.
func (s *Server) Access(workspaceID string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	if w := s.find(workspaceID); w != nil {
		for _, a := range w.Access {
			out = append(out, a.Principal.ID+"="+a.Role)
		}
	}
	slices.Sort(out)
	return out
}

// Writes returns the changes that were accepted, as "METHOD principal role".
func (s *Server) Writes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.writes)
}

// ResetWrites forgets the recorded changes.
func (s *Server) ResetWrites() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes = nil
}

// Fail makes every "METHOD principal" write answer with status until Heal.
func (s *Server) Fail(method, principalID string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures[method+" "+principalID] = status
}

// Heal removes all injected failures.
func (s *Server) Heal() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures = map[string]int{}
}

// Throttle answers 429 to the next n requests.
func (s *Server) Throttle(n int, retryAfter string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.throttle, s.retryAfter = n, retryAfter
}

// Sleeps returns the waits the client asked for.
func (s *Server) Sleeps() []time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sleeps)
}

// Requests returns "METHOD path" for every request.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

func (s *Server) find(id string) *Workspace {
	for _, w := range s.workspaces {
		if w.ID == id {
			return w
		}
	}
	return nil
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func fail(w http.ResponseWriter, status int, code string) {
	reply(w, status, map[string]any{"errorCode": code, "message": "fake: " + code, "requestId": "00000000-0000-0000-0000-000000000000"})
}

// page writes one page of items under key, with the continuation fields.
func page[T any](s *Server, w http.ResponseWriter, r *http.Request, key string, items []T) {
	start := 0
	if token := r.URL.Query().Get("continuationToken"); token != "" {
		start, _ = strconv.Atoi(strings.TrimPrefix(token, "from="))
	}
	end := len(items)
	if s.PageSize > 0 {
		end = min(start+s.PageSize, len(items))
	}
	body := map[string]any{key: append([]T{}, items[min(start, end):end]...)}
	if end < len(items) {
		// Like the real service, the token comes back already escaped.
		token := "from%3D" + strconv.Itoa(end)
		q := r.URL.Query()
		q.Del("continuationToken")
		extra := ""
		if len(q) > 0 {
			extra = q.Encode() + "&"
		}
		body["continuationToken"] = token
		body["continuationUri"] = s.server.URL + r.URL.Path + "?" + extra + "continuationToken=" + token
	}
	reply(w, http.StatusOK, body)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, r.Method+" "+r.URL.Path)

	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer e30.") {
		fail(w, http.StatusUnauthorized, "Unauthorized")
		return
	}
	if s.throttle > 0 {
		s.throttle--
		w.Header().Set("Retry-After", s.retryAfter)
		fail(w, http.StatusTooManyRequests, "RequestBlocked")
		return
	}

	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case len(parts) >= 4 && parts[1] == "workspaces" && parts[3] == "roleAssignments":
		s.roles(w, r, parts)
	case len(parts) == 3 && parts[1] == "operations":
		s.operations[parts[2]]++
		if s.operations[parts[2]] < 2 {
			w.Header().Set("Retry-After", "2")
			reply(w, http.StatusOK, map[string]any{"status": "Running"})
			return
		}
		reply(w, http.StatusOK, map[string]any{"status": "Succeeded"})
	case len(parts) >= 3 && parts[1] == "admin" && s.AdminDenied:
		fail(w, http.StatusForbidden, "InsufficientPrivileges")
	case r.URL.Path == "/v1/admin/tenantsettings":
		page(s, w, r, "value", s.Settings)
	case r.URL.Path == "/v1/admin/workspaces":
		if r.URL.Query().Get("type") != "Workspace" || r.URL.Query().Get("state") != "Active" {
			fail(w, http.StatusBadRequest, "BadRequest")
			return
		}
		var out []map[string]any
		for _, ws := range s.workspaces {
			out = append(out, map[string]any{"id": ws.ID, "name": ws.Name, "capacityId": ws.CapacityID, "type": "Workspace", "state": "Active"})
		}
		page(s, w, r, "workspaces", out)
	case len(parts) == 5 && parts[1] == "admin" && parts[4] == "users":
		ws := s.find(parts[3])
		if ws == nil {
			fail(w, http.StatusNotFound, "EntityNotFound")
			return
		}
		var out []map[string]any
		for _, a := range ws.Access {
			out = append(out, map[string]any{
				"principal":              map[string]any{"id": a.Principal.ID, "type": a.Principal.Type, "displayName": "Someone"},
				"workspaceAccessDetails": map[string]any{"type": "Workspace", "workspaceRole": a.Role},
			})
		}
		page(s, w, r, "accessDetails", out)
	default:
		fail(w, http.StatusNotFound, "EntityNotFound")
	}
}

func (s *Server) roleOf(ws *Workspace, id string) int {
	return slices.IndexFunc(ws.Access, func(a fabric.RoleAssignment) bool { return a.ID == id })
}

func (s *Server) callerIsAdmin(ws *Workspace) bool {
	return slices.ContainsFunc(ws.Access, func(a fabric.RoleAssignment) bool {
		return a.Role == "Admin" && (a.ID == s.CallerID || slices.Contains(s.CallerGroups, a.ID))
	})
}

func (s *Server) roles(w http.ResponseWriter, r *http.Request, parts []string) {
	ws := s.find(parts[2])
	if ws == nil {
		fail(w, http.StatusNotFound, "WorkspaceNotFound")
		return
	}
	if r.Method == http.MethodGet {
		page(s, w, r, "value", ws.Access)
		return
	}

	var body struct {
		Principal fabric.Principal `json:"principal"`
		Role      string           `json:"role"`
	}
	if r.Method != http.MethodDelete {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fail(w, http.StatusBadRequest, "BadRequest")
			return
		}
	}
	id := body.Principal.ID
	if len(parts) == 5 {
		id = parts[4]
	}
	if status, ok := s.failures[r.Method+" "+id]; ok {
		fail(w, status, "UnknownError")
		return
	}
	if !s.callerIsAdmin(ws) {
		fail(w, http.StatusForbidden, "InsufficientWorkspaceRole")
		return
	}

	i := s.roleOf(ws, id)
	admins := 0
	for _, a := range ws.Access {
		if a.Role == "Admin" {
			admins++
		}
	}
	switch r.Method {
	case http.MethodPost:
		if s.Directory != nil && s.Directory[id] != body.Principal.Type {
			fail(w, http.StatusBadRequest, "PrincipalNotFound")
			return
		}
		if i >= 0 {
			fail(w, http.StatusConflict, "PrincipalAlreadyHasWorkspaceRolePermissions")
			return
		}
		ws.Access = append(ws.Access, Assignment(id, body.Principal.Type, body.Role))
	case http.MethodPatch, http.MethodDelete:
		if i < 0 {
			fail(w, http.StatusBadRequest, "PrincipalWithoutWorkspaceRolePermissions")
			return
		}
		if ws.Access[i].Role == "Admin" && admins == 1 && body.Role != "Admin" {
			fail(w, http.StatusForbidden, "InsufficientPrivileges")
			return
		}
		if r.Method == http.MethodPatch {
			ws.Access[i].Role = body.Role
		} else {
			ws.Access = slices.Delete(ws.Access, i, i+1)
		}
	}
	s.writes = append(s.writes, strings.TrimSpace(r.Method+" "+id+" "+body.Role))

	if s.LongRunning {
		op := fmt.Sprintf("op-%d", len(s.writes))
		w.Header().Set("x-ms-operation-id", op)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch r.Method {
	case http.MethodPost:
		reply(w, http.StatusCreated, ws.Access[len(ws.Access)-1])
	default:
		w.WriteHeader(http.StatusOK)
	}
}
