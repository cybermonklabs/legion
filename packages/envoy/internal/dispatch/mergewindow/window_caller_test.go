package mergewindow_test

import (
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

var windowCallers = []string{"merge_window", "merge_window_list"}

type rateHeaders struct {
	next  http.RoundTripper
	reset string
}

func (r rateHeaders) RoundTrip(request *http.Request) (*http.Response, error) {
	response, err := r.next.RoundTrip(request)
	if response != nil {
		resource := githubrate.Core
		if githubtest.Path(request.URL.Path) == "/graphql" {
			resource = githubrate.GraphQL
		}
		response.Header.Set("X-RateLimit-Resource", resource)
		response.Header.Set("X-RateLimit-Used", "1")
		response.Header.Set("X-RateLimit-Limit", "5000")
		response.Header.Set("X-RateLimit-Reset", r.reset)
	}
	return response, err
}

func TestWindowCallerCountsEveryGitHubCallOfTheWindow(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h := x.h
	ctx := t.Context()
	recorder := &requestRecorder{}
	counter := githubrate.NewCounter()
	reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	counted := h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: rateHeaders{next: recorder, reset: reset}}), githubapp.WithRateCounter(counter))

	minted := func(seen int) []seenRequest {
		return slices.DeleteFunc(recorder.requests()[seen:], func(r seenRequest) bool { return !h.GitHub.Minted(r.token) })
	}
	step := func(name string, run func()) []seenRequest {
		t.Helper()
		seen := len(recorder.requests())
		run()
		calls := minted(seen)
		if len(calls) == 0 {
			t.Fatalf("%s made no call with a token the App minted, so its count proves nothing", name)
		}
		return calls
	}
	reconcile := delivery.NewWindowReconcile(h.Store.Pool, counted, h.CI, []string{mergewindowtest.Repo}, nil)
	step("the reconcile's complete pass", func() {
		if err := reconcile.Pass(ctx); err != nil {
			t.Fatalf("the complete pass: %v", err)
		}
	})
	at := time.Now().UTC()
	h.GitHub.Edit(2, func(p *mergewindowtest.Pull) {
		p.Approvals = append(p.Approvals, mergewindowtest.Review{Reviewer: "bob", Commit: x.q, WriteAccess: true, ID: 99, SubmittedAt: at})
	})
	h.Deliver(map[string]any{"kind": "review", "action": "submitted", "number": "2", "author": "bob", "review_id": "99",
		"state": "approved", "commit_id": x.q, "head_sha": x.q, "submitted_at": at.Format(time.RFC3339Nano)})
	step("the reconcile's refresh", func() {
		if err := reconcile.Refresh(ctx); err != nil {
			t.Fatalf("the refresh: %v", err)
		}
	})
	evaluator := replica(h.Evaluator)
	evaluator.GitHub = counted
	h.GitHub.FaultNextCheckCreate(mergewindowtest.CheckCreateFault{Head: x.p, Conclusion: "failure", LoseResponse: true})
	posts := step("the evaluator's pass", func() { evaluator.Pass(ctx) })
	h.Clock.Advance(time.Minute)
	reads := step("the evaluator's pass after a lost answer", func() { evaluator.Pass(ctx) })
	for _, want := range []struct {
		what  string
		calls []seenRequest
		match func(seenRequest) bool
	}{
		{"a scoped token mint's read of the repository", posts, func(r seenRequest) bool {
			return r.method == http.MethodGet && r.path == "/repos/"+mergewindowtest.Repo
		}},
		{"a check-run write", posts, func(r seenRequest) bool {
			return r.method == http.MethodPost && strings.HasSuffix(r.path, "/check-runs")
		}},
		{"a check-run read", reads, func(r seenRequest) bool {
			return r.method == http.MethodGet && strings.HasSuffix(r.path, "/check-runs")
		}},
	} {
		if !slices.ContainsFunc(want.calls, want.match) {
			t.Fatalf("the evaluator made no %s with a token the App minted, so its count proves nothing; GitHub saw %+v", want.what, want.calls)
		}
	}

	core, graphql, _, _ := counted.OwnCalls(1)
	total := 0
	counts := map[string]int{}
	for resource, kinds := range map[string]map[string]int{githubrate.Core: core, githubrate.GraphQL: graphql} {
		for kind, n := range kinds {
			total += n
			counts[kind] += n
			if !slices.Contains(windowCallers, kind) {
				t.Errorf("the rate reading counts %d of the window's %s calls under %q, want every one under %q: %v", n, resource, kind, windowCallers, slices.Sorted(maps.Keys(kinds)))
			}
		}
	}
	for _, caller := range windowCallers {
		if counts[caller] == 0 {
			t.Errorf("the rate reading counts none of the window's calls under %q: %v", caller, counts)
		}
	}
	if core["merge_window_list"] != 0 {
		t.Errorf("the rate reading counts %d REST calls under merge_window_list, which names the GraphQL reads of the open pull requests alone", core["merge_window_list"])
	}
	if want := len(minted(0)); total != want {
		t.Errorf("the rate reading counts %d of the window's calls, GitHub saw %d made with a token the App minted", total, want)
	}
}
