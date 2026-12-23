package fabric_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gustcol/terraform-provider-fabricguard/internal/fabric"
	"github.com/gustcol/terraform-provider-fabricguard/internal/fabrictest"
)

const ws = "11111111-0000-0000-0000-000000000000"

func setup(t *testing.T, n int) (*fabrictest.Server, *fabric.Client) {
	t.Helper()
	s := fabrictest.New(t)
	list := []fabric.RoleAssignment{fabrictest.Assignment(s.CallerID, "User", "Admin")}
	for i := range n - 1 {
		list = append(list, fabrictest.Assignment("p"+strconv.Itoa(i), "Group", "Viewer"))
	}
	s.AddWorkspace(ws, "one", list...)
	c, err := s.Client()
	if err != nil {
		t.Fatal(err)
	}
	return s, c
}

func TestPagination(t *testing.T) {
	s, c := setup(t, 7)
	s.PageSize = 3
	got, err := c.ListRoleAssignments(context.Background(), ws)
	if err != nil || len(got) != 7 {
		t.Fatalf("got %d, %v", len(got), err)
	}
	if n := len(s.Requests()); n != 3 {
		t.Fatalf("%d requests, want 3", n)
	}
	// The admin list keeps its filters from page to page.
	s.AddWorkspace("2", "two")
	s.AddWorkspace("3", "three")
	all, err := c.ListWorkspaces(context.Background())
	if err != nil || len(all) != 3 {
		t.Fatalf("got %v, %v", all, err)
	}
}

// raw serves fixed answers, for shapes the fake does not produce.
func raw(t *testing.T, h http.HandlerFunc) (*fabric.Client, *[]time.Duration) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	var sleeps []time.Duration
	c, err := fabric.New(fabrictest.Credential("x", "user"), fabric.Options{
		Endpoint: srv.URL, Transport: srv.Client().Transport,
		Sleep: func(_ context.Context, d time.Duration) error { sleeps = append(sleeps, d); return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	return c, &sleeps
}

func TestContinuationStaysOnTheSameHost(t *testing.T) {
	var queries []string
	c, _ := raw(t, func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		if r.URL.RawQuery == "" {
			_, _ = w.Write([]byte(`{"value":[],"continuationUri":"https://evil.example.com/x","continuationToken":"ab%3D"}`))
			return
		}
		_, _ = w.Write([]byte("\xef\xbb\xbf" + `{"value":[],"continuationUri":null,"continuationToken":null}`))
	})
	if _, err := c.ListRoleAssignments(context.Background(), ws); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(queries, []string{"", "continuationToken=ab%3D"}) {
		t.Fatalf("queries %q", queries)
	}
}

func TestBadAnswers(t *testing.T) {
	for body, want := range map[string]string{
		`{"items":[]}`:                         `no "value" field`,
		`{"value":[],"continuationToken":"a"}`: "same page twice",
		`{"value":[],"continuationUri":"https://evil.example.com/next"}`: "another host",
		`not json`: "reading the answer",
	} {
		c, _ := raw(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
		_, err := c.ListRoleAssignments(context.Background(), ws)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", body, err)
		}
	}
}

func TestThrottling(t *testing.T) {
	s, c := setup(t, 2)
	s.Throttle(2, "7")
	if _, err := c.ListRoleAssignments(context.Background(), ws); err != nil {
		t.Fatal(err)
	}
	if got := s.Sleeps(); !slices.Equal(got, []time.Duration{7 * time.Second, 7 * time.Second}) {
		t.Fatalf("sleeps %v", got)
	}

	// A write that was throttled was not applied, so it is sent again.
	s.Throttle(1, "1")
	if err := c.AddRoleAssignment(context.Background(), ws, fabric.Principal{ID: "new", Type: "Group"}, "Viewer"); err != nil {
		t.Fatal(err)
	}
	if got := s.Writes(); len(got) != 1 {
		t.Fatalf("writes %v", got)
	}

	s.Throttle(100, "1")
	_, err := c.ListRoleAssignments(context.Background(), ws)
	if !fabric.HasStatus(err, http.StatusTooManyRequests) {
		t.Fatalf("got %v", err)
	}
}

func TestThrottlingTooLong(t *testing.T) {
	s, c := setup(t, 1)
	s.Throttle(1, "3600")
	_, err := c.ListRoleAssignments(context.Background(), ws)
	if err == nil || !strings.Contains(err.Error(), "asked to wait 1h0m0s") || len(s.Sleeps()) != 0 {
		t.Fatalf("got %v, sleeps %v", err, s.Sleeps())
	}
}

func TestOnlyReadsRetryGatewayErrors(t *testing.T) {
	count := map[string]int{}
	c, _ := raw(t, func(w http.ResponseWriter, r *http.Request) {
		count[r.Method]++
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	_, _ = c.ListRoleAssignments(context.Background(), ws)
	_ = c.DeleteRoleAssignment(context.Background(), ws, "x")
	if count["GET"] != 6 || count["DELETE"] != 1 {
		t.Fatalf("attempts %v", count)
	}
}

func TestLongRunningOperation(t *testing.T) {
	s, c := setup(t, 2)
	s.LongRunning = true
	if err := c.UpdateRoleAssignment(context.Background(), ws, "p0", "Member"); err != nil {
		t.Fatal(err)
	}
	requests := s.Requests()
	if len(requests) != 3 || !strings.HasPrefix(requests[2], "GET /v1/operations/") {
		t.Fatalf("requests %v", requests)
	}
	if got := s.Sleeps(); !slices.Equal(got, []time.Duration{time.Second, 2 * time.Second}) {
		t.Fatalf("sleeps %v", got)
	}
}

func TestLongRunningFailure(t *testing.T) {
	c, _ := raw(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"status":"Failed","error":{"errorCode":"Nope","message":"it broke"}}`))
			return
		}
		w.Header().Set("x-ms-operation-id", "1")
		w.WriteHeader(http.StatusAccepted)
	})
	err := c.DeleteRoleAssignment(context.Background(), ws, "x")
	if !fabric.HasCode(err, "Nope") || !strings.Contains(err.Error(), "Failed") {
		t.Fatalf("got %v", err)
	}

	// An operation on another host is not followed.
	c, _ = raw(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://evil.example.com/op")
		w.WriteHeader(http.StatusAccepted)
	})
	if err := c.DeleteRoleAssignment(context.Background(), ws, "x"); err == nil {
		t.Fatal("expected an error")
	}
}

func TestRedirectNotFollowed(t *testing.T) {
	hits := 0
	c, _ := raw(t, func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	_, err := c.ListRoleAssignments(context.Background(), ws)
	if !fabric.HasStatus(err, http.StatusTemporaryRedirect) || hits != 1 {
		t.Fatalf("got %v after %d requests", err, hits)
	}
}

func TestHTTPSOnly(t *testing.T) {
	for _, endpoint := range []string{"http://api.fabric.microsoft.com", "ftp://x", "nonsense"} {
		if _, err := fabric.New(nil, fabric.Options{Endpoint: endpoint}); err == nil {
			t.Errorf("%s was accepted", endpoint)
		}
	}
}

func TestCaller(t *testing.T) {
	for idType, want := range map[string]string{"user": "User", "app": "ServicePrincipal"} {
		c, err := fabric.New(fabrictest.Credential("ABC", idType), fabric.Options{})
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.Caller(context.Background())
		if err != nil || got != (fabric.Identity{ObjectID: "abc", Type: want}) {
			t.Fatalf("got %+v, %v", got, err)
		}
	}
	c, _ := fabric.New(fabrictest.Credential("", "user"), fabric.Options{})
	if _, err := c.Caller(context.Background()); err == nil {
		t.Fatal("a token without oid was accepted")
	}
}
