package githubapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// fakeFacts holds the pull requests and heads a test stores, by number and by commit, and records
// what the proxy asked it.
type fakeFacts struct {
	mu    sync.Mutex
	pulls map[int]PullRequest
	heads map[string]Head
	names map[int64]string
	err   error
	asked []string
}

func (f *fakeFacts) PullRequest(_ context.Context, repository string, number int) (PullRequest, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, fmt.Sprintf("pull %s#%d", repository, number))
	pull, ok := f.pulls[number]
	return pull, ok, f.err
}

func (f *fakeFacts) Head(_ context.Context, repository, sha string) (Head, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, "head "+repository+"@"+sha)
	head, ok := f.heads[sha]
	return head, ok, f.err
}

func (f *fakeFacts) RepositoryName(_ context.Context, id int64) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, fmt.Sprintf("name of %d", id))
	name, ok := f.names[id]
	return name, ok, f.err
}

func (f *fakeFacts) set(change func(f *fakeFacts)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func (f *fakeFacts) wasAsked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

// factsRequest is cacheRequest with the facts the proxy answers from, as the routes package's mount
// passes the server's (router.apiGithubRest).
func factsRequest(client *githubapp.Client, facts Facts, cache *responseCache, path string) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, Prefix+path, nil)
	request = request.WithContext(githubrate.WithCaller(request.Context(), GitHubProxyCaller))
	proxyREST(response, request, client, facts, namedByNobody, allowItem, cache)
	return response
}

func storedRun(id int64, name, conclusion string, suite int64) CheckRun {
	return CheckRun{ID: id, Name: name, Status: "completed", Conclusion: new(conclusion), App: &GitHubID{ID: 15368}, CheckSuite: &GitHubID{ID: suite}}
}

func wantStored(t *testing.T, what string, got *httptest.ResponseRecorder, want string) {
	t.Helper()
	if got.Code != http.StatusOK || got.Body.String() != want+"\n" || got.Header().Get("Content-Type") != "application/json" ||
		got.Header().Get("X-Dispatch-Source") != "stored" {
		t.Fatalf("%s: status %d body %q Content-Type %q X-Dispatch-Source %q, want 200 %q application/json stored", what, got.Code, got.Body.String(),
			got.Header().Get("Content-Type"), got.Header().Get("X-Dispatch-Source"), want)
	}
}

func TestAPollTheFactsAnswerMakesNoGitHubCall(t *testing.T) {
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	facts := &fakeFacts{
		pulls: map[int]PullRequest{701: {Head: PullRequestHead{SHA: headSHA}, State: "closed", Merged: true, Title: "Landed"}},
		heads: map[string]Head{headSHA: {
			CheckRuns:    []CheckRun{storedRun(3, "build", "success", 6), {ID: 4, Name: "scan", Status: "queued"}},
			WorkflowRuns: []WorkflowRun{{CheckSuiteID: 6, Event: "pull_request", Path: ".github/workflows/ci.yml"}},
		}},
	}
	for range 3 {
		wantStored(t, "the pull request", factsRequest(client, facts, cache, "repos/acme/web/pulls/701"),
			`{"head":{"sha":"`+headSHA+`"},"merged":true,"state":"closed","title":"Landed"}`)
		wantStored(t, "the check runs", factsRequest(client, facts, cache, "repos/acme/web/commits/"+headSHA+"/check-runs?per_page=100&page=1"),
			`{"check_runs":[{"id":3,"name":"build","status":"completed","conclusion":"success","app":{"id":15368},"check_suite":{"id":6}},`+
				`{"id":4,"name":"scan","status":"queued","conclusion":null,"app":null,"check_suite":null}]}`)
		wantStored(t, "the workflow runs", factsRequest(client, facts, cache, "repos/acme/web/actions/runs?head_sha="+headSHA+"&per_page=100&page=1"),
			`{"total_count":1,"workflow_runs":[{"check_suite_id":6,"event":"pull_request","path":".github/workflows/ci.yml"}]}`)
		now = now.Add(30 * time.Second)
	}
	if seen := fake.seen(); len(seen) != 0 {
		t.Fatalf("the proxy read GitHub %d times (%q), want none: the facts hold every answer", len(seen), seen)
	}
	if asked := fake.lookedUp(); asked != 1 {
		t.Fatalf("the proxy looked the installation up %d times, want once: a stored answer still needs the App installed", asked)
	}
	want := []string{"pull acme/web#701", "head acme/web@" + headSHA, "head acme/web@" + headSHA}
	if asked := facts.wasAsked(); !slices.Equal(asked, slices.Concat(want, want, want)) {
		t.Fatalf("the proxy asked the facts %q, want %q three times", asked, want)
	}
}

// The proxy keeps no stored answer: each poll asks the facts again, so the poll after an event's
// write answers what the event wrote.
func TestEachPollAsksTheFactsAgain(t *testing.T) {
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	facts := &fakeFacts{pulls: map[int]PullRequest{702: {Head: PullRequestHead{SHA: headSHA}, State: "open", Title: "Ship it"}}}
	wantStored(t, "the first poll", factsRequest(client, facts, cache, "repos/acme/web/pulls/702"),
		`{"head":{"sha":"`+headSHA+`"},"merged":false,"state":"open","title":"Ship it"}`)
	facts.set(func(f *fakeFacts) {
		f.pulls[702] = PullRequest{Head: PullRequestHead{SHA: headSHA}, State: "closed", Merged: true, Title: "Ship it"}
	})
	wantStored(t, "the poll a second later", factsRequest(client, facts, cache, "repos/acme/web/pulls/702"),
		`{"head":{"sha":"`+headSHA+`"},"merged":true,"state":"closed","title":"Ship it"}`)
	if seen := fake.seen(); len(seen) != 0 {
		t.Fatalf("the proxy read GitHub %d times (%q), want none", len(seen), seen)
	}
}

// A read the facts cannot answer goes to GitHub once, and a later poll revalidates it under the same
// installation token with the ETag GitHub gave, which a 304 answers at no cost. An issue is never
// asked of the facts: Dispatch stores no issue.
func TestAPollTheFactsCannotAnswerMakesOneConditionalGitHubRead(t *testing.T) {
	for _, read := range []struct {
		path  string
		asked []string
	}{
		{"repos/acme/web/pulls/705", []string{"pull acme/web#705", "pull acme/web#705"}},
		{"repos/acme/web/issues/707", nil},
		{"repos/acme/web/commits/" + headSHA + "/check-runs?per_page=100&page=1", []string{"head acme/web@" + headSHA, "head acme/web@" + headSHA}},
	} {
		t.Run(read.path, func(t *testing.T) {
			client, fake := newProxyRig(t)
			now := time.Now()
			cache := clockedCache(&now)
			facts := &fakeFacts{}
			var validators []string
			fake.read = func(w http.ResponseWriter, r *http.Request) {
				validators = append(validators, r.Header.Get("If-None-Match"))
				w.Header().Set("ETag", `"v1"`)
				if r.Header.Get("If-None-Match") == `"v1"` {
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"state":"open","title":"From GitHub","check_runs":[]}`)
			}
			for range 2 {
				if got := factsRequest(client, facts, cache, read.path); got.Code != http.StatusOK {
					t.Fatalf("status %d body %q, want GitHub's answer", got.Code, got.Body.String())
				}
				now = now.Add(30 * time.Second)
			}
			want := []string{"GET /" + read.path + " Bearer ghs_installation_11", "GET /" + read.path + " Bearer ghs_installation_11"}
			if seen := fake.seen(); !slices.Equal(seen, want) {
				t.Fatalf("GitHub reads %q, want %q", seen, want)
			}
			if want := []string{"", `"v1"`}; !slices.Equal(validators, want) {
				t.Fatalf("If-None-Match of the two reads = %q, want %q: the second poll revalidates", validators, want)
			}
			if asked := facts.wasAsked(); !slices.Equal(asked, read.asked) {
				t.Fatalf("the proxy asked the facts %q, want %q", asked, read.asked)
			}
		})
	}
}

//nolint:paralleltest // it swaps the default logger and access output (logtest.SetDefault, accesslog.SetOutput).
func TestAPollWhoseFactsFailIsReadFromGitHub(t *testing.T) {
	const canary = "PLANTED-facts-canary"
	const cause = "dial postgres://dispatch:" + canary + "@db.example.invalid/dispatch: connection refused"
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	facts := &fakeFacts{pulls: map[int]PullRequest{706: {State: "open"}}, err: errors.New(cause)}
	logged := captureProxyLog(t)
	if got := factsRequest(client, facts, cache, "repos/acme/web/pulls/706"); got.Code != http.StatusOK || got.Body.String() != `{"state":"open","title":"Ship it"}` {
		t.Fatalf("status %d body %q, want GitHub's answer", got.Code, got.Body.String())
	}
	if seen := fake.seen(); len(seen) != 1 {
		t.Fatalf("GitHub reads %q, want one", seen)
	}
	if warned := logged.Lines("could not read the stored facts"); strings.Count(warned, "\n") != 1 ||
		!strings.Contains(warned, "error_types=") || !strings.Contains(warned, "site=") {
		t.Errorf("WARN lines %q, want one facts line with the error's types and site", warned)
	}
	if logs := logged.String(); strings.Contains(logs, canary) || strings.Contains(logs, "connection refused") {
		t.Errorf("the log holds the facts error's text:\n%s", logs)
	}
}

// A stored answer is served only under a token that holds the permission GitHub's read of it
// needs, and a head's check runs or workflow runs only under one that holds both lists'
// permissions, since the dashboard joins them: an installation that grants Checks read and no
// Actions read gets GitHub's answer to both, never the store's.
func TestAStoredAnswerNeedsTheGrantGitHubsReadNeeds(t *testing.T) {
	client, fake := newProxyRig(t)
	fake.permissions = map[string]string{"pull_requests": "read", "checks": "read"}
	now := time.Now()
	cache := clockedCache(&now)
	facts := &fakeFacts{
		pulls: map[int]PullRequest{708: {Head: PullRequestHead{SHA: headSHA}, State: "open", Title: "Stored"}},
		heads: map[string]Head{headSHA: {CheckRuns: []CheckRun{storedRun(3, "build", "success", 6)}, WorkflowRuns: []WorkflowRun{}}},
	}
	wantStored(t, "the pull request", factsRequest(client, facts, cache, "repos/acme/web/pulls/708"),
		`{"head":{"sha":"`+headSHA+`"},"merged":false,"state":"open","title":"Stored"}`)
	for _, path := range []string{
		"repos/acme/web/commits/" + headSHA + "/check-runs?per_page=100&page=1",
		"repos/acme/web/actions/runs?head_sha=" + headSHA + "&per_page=100&page=1",
	} {
		if got := factsRequest(client, facts, cache, path); got.Code != http.StatusOK || got.Header().Get("X-Dispatch-Source") != "github" {
			t.Fatalf("GET %s under a token without its grant: status %d source %q body %s, want GitHub's answer", path, got.Code, got.Header().Get("X-Dispatch-Source"), got.Body.String())
		}
	}
	if seen := fake.seen(); len(seen) != 2 {
		t.Fatalf("GitHub reads %q, want the check runs and the workflow runs", seen)
	}
	if asked := facts.wasAsked(); !slices.Equal(asked, []string{"pull acme/web#708"}) {
		t.Fatalf("the proxy asked the facts %q, want only the pull request", asked)
	}
}

// A read the dashboard pins to GitHub (X-Dispatch-Source: github), as it does when one poll's
// answers came from both sources, is GitHub's answer whatever the facts hold.
func TestAReadPinnedToGitHubIsReadFromGitHub(t *testing.T) {
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	facts := &fakeFacts{heads: map[string]Head{headSHA: {CheckRuns: []CheckRun{storedRun(3, "build", "success", 6)}, WorkflowRuns: []WorkflowRun{}}}}
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, Prefix+"repos/acme/web/commits/"+headSHA+"/check-runs?per_page=100&page=1", nil)
	request.Header.Set(SourceHeader, SourceGitHub)
	proxyREST(response, request, client, facts, namedByNobody, allowItem, cache)
	if response.Code != http.StatusOK || response.Body.String() != checkRunsTrimmed || response.Header().Get(SourceHeader) != SourceGitHub {
		t.Fatalf("a pinned read: status %d source %q body %q, want GitHub's answer", response.Code, response.Header().Get(SourceHeader), response.Body.String())
	}
	if asked := facts.wasAsked(); len(asked) != 0 {
		t.Fatalf("a pinned read asked the facts %q, want nothing", asked)
	}
	if seen := fake.seen(); len(seen) != 1 {
		t.Fatalf("GitHub reads %q, want one", seen)
	}
}

func TestStoredRunsArePagedAsGitHubPagesThem(t *testing.T) {
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	facts := &fakeFacts{heads: map[string]Head{headSHA: {
		CheckRuns: []CheckRun{storedRun(3, "build", "success", 6), storedRun(4, "lint", "failure", 6), storedRun(9, "scan", "neutral", 8)},
		WorkflowRuns: []WorkflowRun{
			{CheckSuiteID: 6, Event: "pull_request", Path: ".github/workflows/ci.yml"},
			{CheckSuiteID: 8, Event: "push", Path: ".github/workflows/ci.yml"},
		},
	}}}
	checks := "repos/acme/web/commits/" + headSHA + "/check-runs"
	for _, page := range []struct{ query, want string }{
		{"", `{"check_runs":[` +
			`{"id":3,"name":"build","status":"completed","conclusion":"success","app":{"id":15368},"check_suite":{"id":6}},` +
			`{"id":4,"name":"lint","status":"completed","conclusion":"failure","app":{"id":15368},"check_suite":{"id":6}},` +
			`{"id":9,"name":"scan","status":"completed","conclusion":"neutral","app":{"id":15368},"check_suite":{"id":8}}]}`},
		{"?per_page=2&page=2", `{"check_runs":[{"id":9,"name":"scan","status":"completed","conclusion":"neutral","app":{"id":15368},"check_suite":{"id":8}}]}`},
		{"?page=2&per_page=2", `{"check_runs":[{"id":9,"name":"scan","status":"completed","conclusion":"neutral","app":{"id":15368},"check_suite":{"id":8}}]}`},
		{"?per_page=100&page=2", `{"check_runs":[]}`},
		{"?per_page=100&page=99999999999999999", `{"check_runs":[]}`},
		{"?per_page=100&page=9223372036854775808", `{"check_runs":[]}`},
		{"?per_page=2&page=0", `{"check_runs":[` +
			`{"id":3,"name":"build","status":"completed","conclusion":"success","app":{"id":15368},"check_suite":{"id":6}},` +
			`{"id":4,"name":"lint","status":"completed","conclusion":"failure","app":{"id":15368},"check_suite":{"id":6}}]}`},
		{"?per_page=99999999999999999999&page=1", `{"check_runs":[` +
			`{"id":3,"name":"build","status":"completed","conclusion":"success","app":{"id":15368},"check_suite":{"id":6}},` +
			`{"id":4,"name":"lint","status":"completed","conclusion":"failure","app":{"id":15368},"check_suite":{"id":6}},` +
			`{"id":9,"name":"scan","status":"completed","conclusion":"neutral","app":{"id":15368},"check_suite":{"id":8}}]}`},
	} {
		wantStored(t, "check runs"+page.query, factsRequest(client, facts, cache, checks+page.query), page.want)
	}
	wantStored(t, "the second page of workflow runs", factsRequest(client, facts, cache, "repos/acme/web/actions/runs?head_sha="+headSHA+"&per_page=1&page=2"),
		`{"total_count":2,"workflow_runs":[{"check_suite_id":8,"event":"push","path":".github/workflows/ci.yml"}]}`)
	if seen := fake.seen(); len(seen) != 0 {
		t.Fatalf("the proxy read GitHub %d times (%q), want none", len(seen), seen)
	}
}

// GitHub gives a redirected repository by its id alone, so its name costs a read unless a rename event stored it.
func TestProxyReadsARedirectedRepositorysNameOnlyWhereItIsNeededAndNotStored(t *testing.T) {
	t.Parallel()
	hidden, visible := true, false
	stored := map[int64]string{9: "acme/new"}
	for _, tc := range []struct {
		name          string
		names         map[int64]string
		destination   bool
		everyProject  bool
		status, reads int
	}{
		{"a stored name that is hidden", stored, hidden, false, http.StatusNotFound, 0},
		{"a stored name that is visible", stored, visible, false, http.StatusOK, 0},
		{"no stored name, and GitHub's is hidden", nil, hidden, false, http.StatusNotFound, 1},
		{"no stored name, and GitHub's is visible", nil, visible, false, http.StatusOK, 1},
		{"a reader from whom nothing is hidden", nil, visible, true, http.StatusOK, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client, fake := newProxyRig(t)
			fake.read = func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/web/pulls/7":
					w.Header().Set("Location", githubtest.URL(r, "/repositories/9/pulls/7"))
					w.WriteHeader(http.StatusMovedPermanently)
				case "/repositories/9":
					answering(`{"id":9,"full_name":"acme/new"}`)(w, r)
				default:
					answering(`{"number":7,"title":"renamed"}`)(w, r)
				}
			}
			response := httptest.NewRecorder()
			proxyREST(response, httptest.NewRequest(http.MethodGet, Prefix+"repos/acme/web/pulls/7", nil), client, &fakeFacts{names: tc.names},
				func(_ context.Context, repository string) (bool, error) {
					if repository == "acme/new" {
						return tc.destination, nil
					}
					return false, nil
				},
				func(context.Context, string, RepositoryItem) (RepositoryItemUse, error) {
					return RepositoryItemUse{EveryProject: tc.everyProject}, nil
				}, newResponseCache())
			reads := 0
			for _, read := range fake.seen() {
				if strings.HasPrefix(read, "GET /repositories/9 ") {
					reads++
				}
			}
			if response.Code != tc.status || reads != tc.reads {
				t.Errorf("answered %d %s after %d reads of the name, want %d after %d", response.Code, response.Body.String(), reads, tc.status, tc.reads)
			}
		})
	}
}
