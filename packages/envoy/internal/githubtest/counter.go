package githubtest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

// Kind is the kind of CI read a Counter counts a request under.
type Kind string

const (
	// CheckRuns is a REST read of check runs: one run, a commit's runs, or a suite's runs.
	CheckRuns Kind = "check_runs"
	// CheckSuites is a REST read of check suites: one suite, or a commit's suites.
	CheckSuites Kind = "check_suites"
	// Statuses is a read of commit statuses: REST's /commits/{ref}/status,
	// /commits/{ref}/statuses and /statuses/{ref}, and a GraphQL query of one status context
	// (one holding `context(name:`).
	Statuses Kind = "statuses"
	// Rollups is a GraphQL query of a commit's statusCheckRollup.
	Rollups Kind = "rollups"
	// GraphQLCheckSuites is a GraphQL query of checkSuites.
	GraphQLCheckSuites Kind = "graphql_check_suites"
	// WorkflowRuns is a REST read of workflow runs: one run, one of its attempts, or a list of runs.
	WorkflowRuns Kind = "workflow_runs"
	// Other is every other request, a token mint among them.
	Other Kind = "other"
)

// kinds are the Kinds in the order Summary lists them.
var kinds = []Kind{CheckRuns, CheckSuites, Statuses, Rollups, GraphQLCheckSuites, WorkflowRuns, Other}

// Request is one request a Counter's server took: its method, path and raw query, the Kind it is
// counted under, the caller kind HTTPClient marked it with ("" for a request that did not come
// through HTTPClient, such as one from another process), and its User-Agent.
type Request struct {
	Method, Path, Query string
	Kind                Kind
	Caller              string
	UserAgent           string
}

// Counter is a fake GitHub server that keeps every request it takes, so a test can count the
// CI reads the code under test made, by Kind and by caller kind.
type Counter struct {
	server   *httptest.Server
	mu       sync.Mutex
	requests []Request
}

// callerHeader carries the caller kind from HTTPClient's transport to the Counter's server, which
// records it and removes it before the test's handler reads the request.
const callerHeader = "X-Githubtest-Caller"

// NewCounter starts a fake GitHub server of spec (Serve) that records each request before spec's
// Record and the handler see it; it is closed when the test ends.
func NewCounter(t *testing.T, spec Spec) *Counter {
	t.Helper()
	c := &Counter{}
	record := spec.Record
	spec.Record = func(r *http.Request) {
		c.record(t, r)
		if record != nil {
			record(r)
		}
	}
	c.server = Serve(t, spec)
	return c
}

// URL is the base URL of the Counter's server, the API base a client under test is given.
func (c *Counter) URL() string {
	return c.server.URL
}

// HTTPClient is an HTTP client for githubapp.WithHTTPClient that marks each request with the
// caller kind callerOf reads from the request's context, so the Counter records it in
// Request.Caller. A test passes githubrate.CallerOf: the caller kind is a context value only, which
// no server can see. callerOf is a parameter, not an import, because githubrate's own tests import
// this package.
func (c *Counter) HTTPClient(callerOf func(context.Context) string) *http.Client {
	return &http.Client{Transport: callerTransport{base: c.server.Client().Transport, callerOf: callerOf}}
}

// callerTransport sends each request on base with its caller kind in callerHeader.
type callerTransport struct {
	base     http.RoundTripper
	callerOf func(context.Context) string
}

func (t callerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	marked := r.Clone(r.Context())
	marked.Header.Set(callerHeader, t.callerOf(r.Context()))
	return t.base.RoundTrip(marked)
}

// Count is how many requests the Counter took of kind.
func (c *Counter) Count(kind Kind) int {
	return c.count(func(r Request) bool { return r.Kind == kind })
}

// CountCaller is how many requests the Counter took of kind marked with caller ("" counts the
// requests that carried no mark).
func (c *Counter) CountCaller(kind Kind, caller string) int {
	return c.count(func(r Request) bool { return r.Kind == kind && r.Caller == caller })
}

// Requests are the requests the Counter took, in the order its server took them.
func (c *Counter) Requests() []Request {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.requests)
}

// Summary lists each Kind the Counter took a request of, in kinds' order, with its count and its
// count by caller kind, for a test's failure message: "check_runs 3 (ci_repair 2, other 1);
// statuses 1 (unrecorded 1)", where unrecorded counts the requests that carried no caller mark.
// A Counter that took no request answers UNKNOWN: its server saw nothing, so it can say nothing
// of what the code under test sent, which a count of zero would claim.
func (c *Counter) Summary() string {
	requests := c.Requests()
	if len(requests) == 0 {
		return "UNKNOWN"
	}
	var parts []string
	for _, kind := range kinds {
		callers := map[string]int{}
		total := 0
		for _, r := range requests {
			if r.Kind == kind {
				callers[r.Caller]++
				total++
			}
		}
		if total == 0 {
			continue
		}
		names := make([]string, 0, len(callers))
		for name := range callers {
			names = append(names, name)
		}
		slices.Sort(names)
		counts := make([]string, len(names))
		for i, name := range names {
			shown := name
			if shown == "" {
				shown = "unrecorded"
			}
			counts[i] = fmt.Sprintf("%s %d", shown, callers[name])
		}
		parts = append(parts, fmt.Sprintf("%s %d (%s)", kind, total, strings.Join(counts, ", ")))
	}
	return strings.Join(parts, "; ")
}

func (c *Counter) count(match func(Request) bool) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, r := range c.requests {
		if match(r) {
			n++
		}
	}
	return n
}

// record keeps r with its Kind and caller mark, and removes the mark.
func (c *Counter) record(t *testing.T, r *http.Request) {
	caller := r.Header.Get(callerHeader)
	r.Header.Del(callerHeader)
	kind := restKind(r.URL.EscapedPath())
	if r.Method == http.MethodPost && r.URL.Path == "/graphql" {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("githubtest: read the GraphQL request: %v", err)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		kind = graphQLKind(body)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, Request{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery,
		Kind: kind, Caller: caller, UserAgent: r.UserAgent(),
	})
}

// graphQLKind is the Kind of a GraphQL request body by what its query asks for.
func graphQLKind(body []byte) Kind {
	var request struct {
		Query string `json:"query"`
	}
	if json.Unmarshal(body, &request) != nil {
		return Other
	}
	switch {
	case strings.Contains(request.Query, "context(name:"):
		return Statuses
	case strings.Contains(request.Query, "statusCheckRollup"):
		return Rollups
	case strings.Contains(request.Query, "checkSuites"):
		return GraphQLCheckSuites
	}
	return Other
}

// restPaths are the REST paths of each counted Kind under /repos/{owner}/{repo}/, "*" matching
// one path segment.
var restPaths = []struct {
	kind  Kind
	paths []string
}{
	{CheckRuns, []string{"check-runs", "check-runs/*", "commits/*/check-runs", "check-suites/*/check-runs"}},
	{CheckSuites, []string{"check-suites", "check-suites/*", "commits/*/check-suites"}},
	{Statuses, []string{"commits/*/status", "commits/*/statuses", "statuses/*"}},
	{WorkflowRuns, []string{"actions/runs", "actions/runs/*", "actions/runs/*/attempts/*", "actions/workflows/*/runs"}},
}

// restKind is the Kind of a REST request by its escaped path.
func restKind(path string) Kind {
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(segments) < 4 || segments[0] != "repos" {
		return Other
	}
	rest := segments[3:]
	for _, kind := range restPaths {
		for _, pattern := range kind.paths {
			if matchSegments(strings.Split(pattern, "/"), rest) {
				return kind.kind
			}
		}
	}
	return Other
}

// matchSegments says whether segments match pattern one for one, "*" matching any one segment.
func matchSegments(pattern, segments []string) bool {
	if len(pattern) != len(segments) {
		return false
	}
	for i, p := range pattern {
		if p != "*" && p != segments[i] {
			return false
		}
	}
	return true
}
