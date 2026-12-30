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
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// fakeFacts holds the pull requests and heads a test stores, by number and by commit, and records
// what the proxy asked it.
type fakeFacts struct {
	mu    sync.Mutex
	pulls map[int]PullRequest
	heads map[string]Head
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
	proxyREST(response, request, client, facts, cache)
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

func TestAReadTheFactsAnswerMakesNoGitHubCall(t *testing.T) {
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

func TestAPinnedPullReadUsesGitHubWhileTheCloseWebhookIsPending(t *testing.T) {
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	const path = "repos/acme/web/pulls/701"
	const validator = `"before-close"`
	var mu sync.Mutex
	var validators []string
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		etag := r.Header.Get("If-None-Match")
		mu.Lock()
		validators = append(validators, etag)
		mu.Unlock()
		if etag == validator {
			w.Header().Set("ETag", `"after-close"`)
			fmt.Fprint(w, `{"state":"closed"}`)
			return
		}
		w.Header().Set("ETag", validator)
		fmt.Fprint(w, `{"state":"open"}`)
	}
	if got := cacheRequest(client, cache, path); got.Code != http.StatusOK || got.Body.String() != `{"state":"open"}` {
		t.Fatalf("warming the proxy: status %d body %q", got.Code, got.Body.String())
	}
	facts := &fakeFacts{
		pulls: map[int]PullRequest{701: {Head: PullRequestHead{SHA: headSHA}, State: "open", Title: "Before the webhook"}},
		heads: map[string]Head{headSHA: {}},
	}
	wantStored(t, "the plain pull request read", factsRequest(client, facts, cache, path),
		`{"head":{"sha":"`+headSHA+`"},"merged":false,"state":"open","title":"Before the webhook"}`)
	if got := len(fake.seen()); got != 1 {
		t.Fatalf("the plain read made another upstream request: %d calls, want 1", got)
	}

	revalidate := func(path string, pinned bool) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, Prefix+path, nil)
		request.Header.Set("Cache-Control", "no-cache")
		if pinned {
			request.Header.Set(SourceHeader, SourceGitHub)
		}
		response := httptest.NewRecorder()
		proxyREST(response, request, client, facts, cache)
		return response
	}
	wantStored(t, "a pull read with only no-cache", revalidate(path, false),
		`{"head":{"sha":"`+headSHA+`"},"merged":false,"state":"open","title":"Before the webhook"}`)
	if got := revalidate(path, true); got.Code != http.StatusOK || got.Body.String() != `{"state":"closed"}` ||
		got.Header().Get(SourceHeader) != SourceGitHub {
		t.Fatalf("the revalidating pull request read served status %d source %q body %q, want GitHub's closed answer",
			got.Code, got.Header().Get(SourceHeader), got.Body.String())
	}
	wantStored(t, "the revalidating check runs read",
		revalidate("repos/acme/web/commits/"+headSHA+"/check-runs?per_page=100&page=1", false), `{"check_runs":[]}`)
	wantStored(t, "the revalidating workflow runs read",
		revalidate("repos/acme/web/actions/runs?head_sha="+headSHA+"&per_page=100&page=1", false), `{"total_count":0,"workflow_runs":[]}`)
	if got := len(fake.seen()); got != 2 {
		t.Fatalf("the check list reads made extra upstream requests: %d calls, want 2", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"", validator}; !slices.Equal(validators, want) {
		t.Fatalf("the two upstream reads used ETags %q, want %q", validators, want)
	}
}

func TestEachReadAsksTheFactsAgain(t *testing.T) {
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	facts := &fakeFacts{pulls: map[int]PullRequest{702: {Head: PullRequestHead{SHA: headSHA}, State: "open", Title: "Ship it"}}}
	wantStored(t, "the first read", factsRequest(client, facts, cache, "repos/acme/web/pulls/702"),
		`{"head":{"sha":"`+headSHA+`"},"merged":false,"state":"open","title":"Ship it"}`)
	facts.set(func(f *fakeFacts) {
		f.pulls[702] = PullRequest{Head: PullRequestHead{SHA: headSHA}, State: "closed", Merged: true, Title: "Ship it"}
	})
	wantStored(t, "the read after the write", factsRequest(client, facts, cache, "repos/acme/web/pulls/702"),
		`{"head":{"sha":"`+headSHA+`"},"merged":true,"state":"closed","title":"Ship it"}`)
	if seen := fake.seen(); len(seen) != 0 {
		t.Fatalf("the proxy read GitHub %d times (%q), want none", len(seen), seen)
	}
}

func TestAReadTheFactsCannotAnswerMakesOneConditionalGitHubRead(t *testing.T) {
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
				t.Fatalf("If-None-Match of the two reads = %q, want %q: the second read revalidates", validators, want)
			}
			if asked := facts.wasAsked(); !slices.Equal(asked, read.asked) {
				t.Fatalf("the proxy asked the facts %q, want %q", asked, read.asked)
			}
		})
	}
}

//nolint:paralleltest // it swaps the default logger and access output (logtest.SetDefault, accesslog.SetOutput).
func TestAReadWhoseFactsFailIsReadFromGitHub(t *testing.T) {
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
	for _, read := range []struct{ path, upstreamBody, body string }{
		{"repos/acme/web/commits/" + headSHA + "/check-runs?per_page=100&page=1", checkRunsAnswer, checkRunsTrimmed},
		{"repos/acme/web/actions/runs?head_sha=" + headSHA + "&per_page=100&page=1",
			`{"total_count":1,"workflow_runs":[{"id":5,"check_suite_id":6,"event":"push","path":".github/workflows/ci.yml"}]}`,
			`{"total_count":1,"workflow_runs":[{"check_suite_id":6,"event":"push","path":".github/workflows/ci.yml"}]}` + "\n"},
	} {
		t.Run(read.path, func(t *testing.T) {
			client, fake := newProxyRig(t)
			const validator = `"head-v1"`
			var revalidated atomic.Bool
			fake.read = func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("If-None-Match") == validator {
					revalidated.Store(true)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("ETag", validator)
				answering(read.upstreamBody)(w, r)
			}
			now := time.Now()
			cache := clockedCache(&now)
			facts := &fakeFacts{heads: map[string]Head{headSHA: {CheckRuns: []CheckRun{storedRun(3, "build", "success", 6)}, WorkflowRuns: []WorkflowRun{}}}}
			for _, want := range []string{"whole", "partial"} {
				if want == "partial" {
					facts.set(func(f *fakeFacts) { delete(f.heads, headSHA) })
				}
				request := httptest.NewRequest(http.MethodGet, Prefix+read.path, nil)
				request.Header.Set(SourceHeader, SourceGitHub)
				if want == "partial" {
					request.Header.Set("Cache-Control", "no-cache")
				}
				response := httptest.NewRecorder()
				proxyREST(response, request, client, facts, cache)
				if response.Code != http.StatusOK || response.Body.String() != read.body || response.Header().Get(SourceHeader) != SourceGitHub {
					t.Fatalf("a pinned read: status %d source %q body %q, want GitHub's answer", response.Code, response.Header().Get(SourceHeader), response.Body.String())
				}
				if got := response.Header().Get("X-Dispatch-Record"); got != want {
					t.Errorf("X-Dispatch-Record %q, want %q", got, want)
				}
			}
			if asked := facts.wasAsked(); !slices.Equal(asked, []string{"head acme/web@" + headSHA, "head acme/web@" + headSHA}) {
				t.Fatalf("a pinned read asked the facts %q, want a lookup per response", asked)
			}
			if seen := fake.seen(); len(seen) != 2 || !revalidated.Load() {
				t.Fatalf("GitHub reads %q, want a 200 and a conditional 304 (conditional request received: %t)", seen, revalidated.Load())
			}
			if got := factsRequest(client, facts, cache, read.path).Header().Get("X-Dispatch-Record"); got != "" {
				t.Errorf("unpinned list read returned X-Dispatch-Record %q", got)
			}
		})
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
