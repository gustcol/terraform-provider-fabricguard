// Package fabric is a small client for the parts of the Microsoft Fabric REST
// API this provider uses.
package fabric

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/hashicorp/terraform-plugin-log/tflog"
)

const (
	// Endpoint is the public cloud Fabric API.
	Endpoint = "https://api.fabric.microsoft.com"
	scope    = "https://api.fabric.microsoft.com/.default"

	maxAttempts  = 6
	maxWait      = 5 * time.Minute
	maxOperation = 10 * time.Minute
	maxPages     = 10000
	maxBody      = 32 << 20
)

// Options changes how a Client talks to the API. The zero value is what the
// provider uses. Tests set the fields to reach a local fake server.
type Options struct {
	Endpoint  string
	Transport http.RoundTripper
	UserAgent string
	Sleep     func(context.Context, time.Duration) error
}

// Client calls the Fabric API with a Microsoft Entra token.
type Client struct {
	base      *url.URL
	http      *http.Client
	cred      azcore.TokenCredential
	userAgent string
	sleep     func(context.Context, time.Duration) error

	mu    sync.Mutex
	token azcore.AccessToken
}

// New returns a client. Only https endpoints are accepted.
func New(cred azcore.TokenCredential, o Options) (*Client, error) {
	if o.Endpoint == "" {
		o.Endpoint = Endpoint
	}
	base, err := url.Parse(o.Endpoint)
	if err != nil || base.Scheme != "https" || base.Host == "" {
		return nil, fmt.Errorf("the Fabric endpoint must be an https URL")
	}
	if o.Sleep == nil {
		o.Sleep = sleep
	}
	return &Client{
		base: base,
		cred: cred,
		http: &http.Client{
			Transport: o.Transport,
			Timeout:   100 * time.Second,
			// The API does not redirect. Refusing keeps the token on one host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		userAgent: o.UserAgent,
		sleep:     o.Sleep,
	}, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Pause waits, or returns early when ctx ends.
func (c *Client) Pause(ctx context.Context, d time.Duration) error { return c.sleep(ctx, d) }

func (c *Client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token.Token != "" && time.Until(c.token.ExpiresOn) > 5*time.Minute {
		return c.token.Token, nil
	}
	t, err := c.cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{scope}})
	if err != nil {
		return "", fmt.Errorf("getting a Microsoft Entra token: %w", err)
	}
	c.token = t
	return t.Token, nil
}

// APIError is an error answer from the Fabric API.
type APIError struct {
	Method    string
	Path      string
	Status    int
	Code      string `json:"errorCode"`
	Message   string `json:"message"`
	RequestID string `json:"requestId"`
}

func (e *APIError) Error() string {
	s := fmt.Sprintf("%s %s: HTTP %d", e.Method, e.Path, e.Status)
	if e.Code != "" {
		s += " " + e.Code
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	if e.RequestID != "" {
		s += " (request ID " + e.RequestID + ")"
	}
	return s
}

// HasCode reports whether err is an API error with one of the given error codes.
func HasCode(err error, codes ...string) bool {
	var e *APIError
	if !errors.As(err, &e) {
		return false
	}
	for _, code := range codes {
		if e.Code == code {
			return true
		}
	}
	return false
}

// HasStatus reports whether err is an API error with the given HTTP status.
func HasStatus(err error, status int) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == status
}

type response struct {
	status int
	header http.Header
	body   []byte
}

// send does one API call. It waits and tries again on 429. Reads are also tried
// again on gateway errors. Writes are not, because the service may already have
// applied them.
func (c *Client) send(ctx context.Context, method string, u *url.URL, body any) (*response, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	if !c.sameOrigin(u) {
		return nil, fmt.Errorf("refusing to send a request to %q", u.Host)
	}
	read := method == http.MethodGet

	for attempt := 1; ; attempt++ {
		token, err := c.accessToken(ctx)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("User-Agent", c.userAgent)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		res, err := c.http.Do(req)
		if err != nil {
			if read && attempt < maxAttempts && ctx.Err() == nil {
				if err := c.sleep(ctx, backoff(attempt)); err != nil {
					return nil, err
				}
				continue
			}
			return nil, fmt.Errorf("%s %s: %w", method, u.Path, err)
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, maxBody))
		_ = res.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("%s %s: reading the answer: %w", method, u.Path, err)
		}
		data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
		tflog.Debug(ctx, "Fabric API call", map[string]any{"method": method, "path": u.Path, "status": res.StatusCode})

		retry := res.StatusCode == http.StatusTooManyRequests ||
			read && (res.StatusCode == http.StatusBadGateway ||
				res.StatusCode == http.StatusServiceUnavailable ||
				res.StatusCode == http.StatusGatewayTimeout)

		if res.StatusCode >= 200 && res.StatusCode < 300 {
			return &response{res.StatusCode, res.Header, data}, nil
		}

		apiErr := &APIError{Method: method, Path: u.Path, Status: res.StatusCode}
		_ = json.Unmarshal(data, apiErr) // a non-JSON body still leaves the status
		if !retry || attempt >= maxAttempts {
			return nil, apiErr
		}
		wait, ok := retryAfter(res.Header)
		if !ok {
			wait = backoff(attempt)
		}
		if wait > maxWait {
			return nil, fmt.Errorf("the API asked to wait %s before the next call, more than the %s this provider waits: %w", wait, maxWait, apiErr)
		}
		tflog.Info(ctx, "Fabric API asked to slow down", map[string]any{"path": u.Path, "wait_seconds": wait.Seconds()})
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

func backoff(attempt int) time.Duration {
	return time.Duration(1<<min(attempt, 5)) * time.Second
}

func retryAfter(h http.Header) (time.Duration, bool) {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0, false
	}
	if n, err := strconv.Atoi(v); err == nil && n >= 0 {
		return time.Duration(n) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		return max(time.Until(t), 0), true
	}
	return 0, false
}

func (c *Client) sameOrigin(u *url.URL) bool {
	return u.Scheme == "https" && strings.EqualFold(u.Host, c.base.Host)
}

func (c *Client) url(path string, query url.Values) *url.URL {
	u := c.base.JoinPath(path)
	u.RawQuery = query.Encode()
	return u
}

// write sends a change and waits if the service answers that it is still working.
func (c *Client) write(ctx context.Context, method, path string, body any) error {
	res, err := c.send(ctx, method, c.url(path, nil), body)
	if err != nil {
		return err
	}
	if res.status != http.StatusAccepted {
		return nil
	}
	return c.wait(ctx, method, path, res.header)
}

// wait polls a long running operation until it ends.
func (c *Client) wait(ctx context.Context, method, path string, h http.Header) error {
	var u *url.URL
	if id := h.Get("x-ms-operation-id"); id != "" {
		u = c.url("/v1/operations/"+url.PathEscape(id), nil)
	} else if l, err := url.Parse(h.Get("Location")); err == nil && c.sameOrigin(l) {
		u = l
	} else {
		return fmt.Errorf("%s %s: the API accepted the request but gave no operation to follow", method, path)
	}

	var waited time.Duration
	for {
		d, ok := retryAfter(h)
		d = max(d, time.Second)
		if !ok {
			d = 5 * time.Second
		}
		if waited += d; waited > maxOperation {
			return fmt.Errorf("%s %s: the operation did not end within %s", method, path, maxOperation)
		}
		if err := c.sleep(ctx, d); err != nil {
			return err
		}
		res, err := c.send(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		var op struct {
			Status string    `json:"status"`
			Error  *APIError `json:"error"`
		}
		if err := json.Unmarshal(res.body, &op); err != nil {
			return fmt.Errorf("%s %s: reading the operation state: %w", method, path, err)
		}
		switch op.Status {
		case "Succeeded":
			return nil
		case "NotStarted", "Running":
			h = res.header
		default:
			e := &APIError{Method: method, Path: path, Status: res.status}
			if op.Error != nil {
				e.Code, e.Message = op.Error.Code, op.Error.Message
			}
			return fmt.Errorf("the operation ended as %q: %w", op.Status, e)
		}
	}
}

// list reads every page of a collection. key is the name of the array in the
// answer, which differs between APIs.
func list[T any](ctx context.Context, c *Client, path string, query url.Values, key string) ([]T, error) {
	var all []T
	u := c.url(path, query)
	seen := map[string]bool{}
	for range maxPages {
		seen[u.String()] = true
		res, err := c.send(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		var page map[string]json.RawMessage
		if err := json.Unmarshal(res.body, &page); err != nil {
			return nil, fmt.Errorf("GET %s: reading the answer: %w", path, err)
		}
		// A missing array must not look like an empty list: an empty list of
		// role assignments would lead to wrong changes.
		raw, ok := page[key]
		if !ok {
			return nil, fmt.Errorf("GET %s: the answer has no %q field", path, key)
		}
		var items []T
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, fmt.Errorf("GET %s: reading %q: %w", path, key, err)
		}
		all = append(all, items...)

		next, err := c.nextPage(path, query, page)
		if err != nil || next == nil {
			return all, err
		}
		if seen[next.String()] {
			return nil, fmt.Errorf("GET %s: the API returned the same page twice", path)
		}
		u = next
	}
	return nil, fmt.Errorf("GET %s: more than %d pages", path, maxPages)
}

// nextPage returns nil on the last page.
func (c *Client) nextPage(path string, query url.Values, page map[string]json.RawMessage) (*url.URL, error) {
	var uri, token string
	for name, dst := range map[string]*string{"continuationUri": &uri, "continuationToken": &token} {
		if raw, ok := page[name]; ok {
			if err := json.Unmarshal(raw, dst); err != nil {
				return nil, fmt.Errorf("GET %s: reading %s: %w", path, name, err)
			}
		}
	}
	if uri != "" {
		if u, err := url.Parse(uri); err == nil && c.sameOrigin(u) {
			return u, nil
		}
	}
	if token != "" {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		// The token arrives already escaped.
		if plain, err := url.PathUnescape(token); err == nil {
			token = plain
		}
		q.Set("continuationToken", token)
		return c.url(path, q), nil
	}
	if uri != "" {
		return nil, fmt.Errorf("GET %s: the next page is on another host, refusing to follow it", path)
	}
	return nil, nil
}
