package githubtest

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const counterSHA = "6dcb09b5b57875f334f61aebed695e2e4193db5e"

// The Counter counts each request by the CI read it is: REST check runs, check suites, commit
// statuses and workflow runs by path, and GraphQL queries by what they ask for, a status context
// (context(name:) among the statuses. The test's own handler answers each request with its body
// whole and without the Counter's caller mark. A request a real App client sends under a caller kind
// is counted under that kind, one sent under none under githubrate.Other. A Counter that took no
// request summarises as UNKNOWN, never as a count of zero.
func TestTheCounterCountsEachCIReadByKind(t *testing.T) {
	var mu sync.Mutex
	var queries []string
	counter := NewCounter(t, Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(callerHeader) != "" {
			t.Errorf("the handler saw the Counter's caller mark on %s %s", r.Method, r.URL.Path)
		}
		if r.URL.Path == "/graphql" {
			var body struct {
				Query string `json:"query"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("the handler read no GraphQL request: %v", err)
			}
			mu.Lock()
			queries = append(queries, body.Query)
			mu.Unlock()
		}
		_, _ = w.Write([]byte(`{}`))
	}})
	if got := counter.Summary(); got != "UNKNOWN" {
		t.Fatalf("Summary of a Counter that took no request = %q, want UNKNOWN", got)
	}

	rows := []struct {
		method, path, query string
		want                Kind
	}{
		{http.MethodGet, "/repos/acme/web/check-runs/97", "", CheckRuns},
		{http.MethodGet, "/repos/acme/web/commits/" + counterSHA + "/check-runs?filter=all", "", CheckRuns},
		{http.MethodGet, "/repos/acme/web/check-suites/9001/check-runs?filter=latest&per_page=100&page=1", "", CheckRuns},
		{http.MethodGet, "/repos/acme/web/check-suites/9001", "", CheckSuites},
		{http.MethodGet, "/repos/acme/web/commits/" + counterSHA + "/check-suites", "", CheckSuites},
		{http.MethodGet, "/repos/acme/web/commits/" + counterSHA + "/status", "", Statuses},
		{http.MethodGet, "/repos/acme/web/commits/" + counterSHA + "/statuses?per_page=100", "", Statuses},
		{http.MethodGet, "/repos/acme/web/statuses/" + counterSHA, "", Statuses},
		{http.MethodPost, "/graphql", `query{repository(owner:"acme",name:"web"){object(oid:"x"){... on Commit{status{context(name:"ci/marked"){state}}}}}}`, Statuses},
		{http.MethodPost, "/graphql", `query{h0:repository(owner:"acme",name:"web"){object(oid:"x"){... on Commit{statusCheckRollup{state}}}}}`, Rollups},
		{http.MethodPost, "/graphql", `query{repository(owner:"acme",name:"web"){pullRequests(first:1){nodes{commits(last:1){nodes{commit{checkSuites(first:2){nodes{app{databaseId}}}}}}}}}}`, GraphQLCheckSuites},
		{http.MethodPost, "/graphql", `query{repository(owner:"acme",name:"web"){pullRequests(states:OPEN,first:100){nodes{number}}}}`, Other},
		{http.MethodGet, "/repos/acme/web/actions/runs/50405667600", "", WorkflowRuns},
		{http.MethodGet, "/repos/acme/web/actions/runs/50405667600/attempts/2", "", WorkflowRuns},
		{http.MethodGet, "/repos/acme/web/actions/runs?head_sha=" + counterSHA, "", WorkflowRuns},
		{http.MethodGet, "/repos/acme/web/actions/runs/50405667600/jobs", "", Other},
		{http.MethodGet, "/repos/acme/web/pulls/7", "", Other},
		{http.MethodPost, "/app/installations/1/access_tokens", "", Other},
	}
	// The server's own client, so no other test server's Close reaches its connections.
	plain := counter.server.Client()
	for _, row := range rows {
		var body io.Reader
		if row.query != "" {
			payload, err := json.Marshal(map[string]any{"query": row.query, "variables": map[string]any{}})
			if err != nil {
				t.Fatal(err)
			}
			body = strings.NewReader(string(payload))
		}
		request, err := http.NewRequestWithContext(t.Context(), row.method, counter.URL()+row.path, body)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("User-Agent", "counter-test")
		response, err := plain.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", row.method, row.path, err)
		}
		_ = response.Body.Close()
	}
	requests := counter.Requests()
	if len(requests) != len(rows) {
		t.Fatalf("the Counter recorded %d requests, want %d", len(requests), len(rows))
	}
	want := map[Kind]int{}
	for i, row := range rows {
		want[row.want]++
		if got := requests[i]; got.Kind != row.want || got.Method != row.method || got.UserAgent != "counter-test" || got.Caller != "" {
			t.Errorf("request %d (%s %s) recorded as %+v, want kind %s, user agent counter-test and no caller", i, row.method, row.path, got, row.want)
		}
	}
	for _, kind := range []Kind{CheckRuns, CheckSuites, Statuses, Rollups, GraphQLCheckSuites, WorkflowRuns, Other} {
		if got := counter.Count(kind); got != want[kind] {
			t.Errorf("Count(%s) = %d, want %d", kind, got, want[kind])
		}
	}
	mu.Lock()
	if len(queries) != 4 || queries[0] != rows[8].query {
		t.Errorf("the handler read the GraphQL queries %q, want the four sent, whole", queries)
	}
	mu.Unlock()
	if got, want := counter.Summary(), "check_runs 3 (unrecorded 3); check_suites 2 (unrecorded 2); statuses 4 (unrecorded 4); rollups 1 (unrecorded 1); graphql_check_suites 1 (unrecorded 1); workflow_runs 3 (unrecorded 3); other 4 (unrecorded 4)"; got != want {
		t.Errorf("Summary = %q, want %q", got, want)
	}

	_, key := Key(t)
	gh, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.counter", PEM: key}, counter.URL(),
		githubapp.WithHTTPClient(counter.HTTPClient(githubrate.CallerOf)), githubapp.WithRateCounter(githubrate.NewCounter()))
	if err != nil {
		t.Fatalf("new GitHub client: %v", err)
	}
	repair := githubrate.WithCaller(t.Context(), "ci_repair")
	if _, status, _, err := gh.Read(repair, "ghs_counter", "/repos/acme/web/check-runs/97"); err != nil || status != http.StatusOK {
		t.Fatalf("read a check run: %d, %v", status, err)
	}
	if _, status, _, err := gh.GraphQL(repair, "ghs_counter", rows[8].query, nil); err != nil || status != http.StatusOK {
		t.Fatalf("read a status context: %d, %v", status, err)
	}
	if _, status, _, err := gh.Read(t.Context(), "ghs_counter", "/repos/acme/web/check-suites/9001"); err != nil || status != http.StatusOK {
		t.Fatalf("read a check suite: %d, %v", status, err)
	}
	for _, row := range []struct {
		kind   Kind
		caller string
		want   int
	}{
		{CheckRuns, "ci_repair", 1},
		{Statuses, "ci_repair", 1},
		{CheckSuites, githubrate.Other, 1},
		{CheckSuites, "ci_repair", 0},
		{CheckRuns, githubrate.Other, 0},
		{CheckRuns, "", 3},
	} {
		if got := counter.CountCaller(row.kind, row.caller); got != row.want {
			t.Errorf("CountCaller(%s, %q) = %d, want %d", row.kind, row.caller, got, row.want)
		}
	}
	if got := counter.Count(CheckRuns); got != 4 {
		t.Errorf("Count(check_runs) after the App client's read = %d, want 4", got)
	}
}
