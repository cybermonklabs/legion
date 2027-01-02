package delivery

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// censusRequests counts the GitHub requests of one readiness census.
type censusRequests struct {
	graphQL, queue, list, byNumber, rest int64
	// scopes is the repository each GraphQL request named, in order.
	scopes []string
	// numberScopes is the repository each read by number named.
	numberScopes []string
}

// TestGitHubReadinessCensusRequests runs one readiness census on each path and counts its GitHub
// requests: GraphQL apart from REST, and the merge-queue reads among the GraphQL. The census takes
// the repository's name, default branch and tip from its own first page, so it sends no merge-queue
// read. An empty listing still records coverage.
//
// Fails where the census reads the merge queue, or any other request, before its list.
func TestGitHubReadinessCensusRequests(t *testing.T) {
	t.Parallel()
	// approved is pull #7, approved and mergeable, into branch: a candidate for a read by number
	// when branch is the default branch.
	approved := func(branch string) map[string]any {
		p := readinessTestPull("MERGEABLE", "base")
		p["baseRefName"] = branch
		return p
	}
	// reviewRequired is a pull the census stores from its list alone.
	reviewRequired := func(number int) map[string]any {
		p := windowTestPull(number, "main")
		p["mergeable"], p["reviewDecision"], p["baseRefOid"] = "MERGEABLE", "REVIEW_REQUIRED", "base"
		p["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
		p["potentialMergeCommit"] = map[string]any{"oid": fmt.Sprintf("merge-%d", number), "parents": map[string]any{
			"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": p["headRefOid"]}},
		}}
		return p
	}
	for _, tc := range []struct {
		name string
		// change moves GitHub's answers after the ordinary pass and before the census.
		change func(fake *windowTestGitHub)
		// graphQL and byNumber are the census's GraphQL requests and reads by number; rest is its
		// other requests.
		graphQL, byNumber, rest int64
		complete                bool
	}{
		{name: "empty repository", change: func(fake *windowTestGitHub) { fake.pulls = nil }, graphQL: 1, complete: true},
		{name: "one pull that needs a review", change: func(fake *windowTestGitHub) {
			fake.pulls = []map[string]any{reviewRequired(7)}
		}, graphQL: 1, complete: true},
		{name: "one approved pull", change: func(fake *windowTestGitHub) {
			fake.pulls = []map[string]any{approved("main")}
		}, graphQL: 2, byNumber: 1, rest: 1, complete: true},
		{name: "101 open pulls", change: func(fake *windowTestGitHub) {
			fake.pulls = []map[string]any{approved("main")}
			for n := 8; n <= 107; n++ {
				fake.pulls = append(fake.pulls, reviewRequired(n))
			}
		}, graphQL: 5, byNumber: 1, rest: 1, complete: true},
		{name: "renamed repository", change: func(fake *windowTestGitHub) {
			fake.spelling = "acme/widgets-renamed"
			fake.readinessRepos["acme/widgets-renamed"] = true
			fake.pulls = []map[string]any{approved("main")}
		}, graphQL: 2, byNumber: 1, rest: 2, complete: true},
		{name: "renamed repository with 101 open pulls", change: func(fake *windowTestGitHub) {
			fake.spelling = "acme/widgets-renamed"
			fake.readinessRepos["acme/widgets-renamed"] = true
			fake.pulls = []map[string]any{approved("main")}
			for n := 8; n <= 107; n++ {
				fake.pulls = append(fake.pulls, reviewRequired(n))
			}
		}, graphQL: 5, byNumber: 1, rest: 2, complete: true},
		{name: "default branch moved", change: func(fake *windowTestGitHub) {
			fake.defaultBranch = "release"
			fake.pulls = []map[string]any{approved("release")}
		}, graphQL: 2, byNumber: 1, rest: 1, complete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = []map[string]any{reviewRequired(7)}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			tc.change(fake)
			fake.mu.Unlock()
			got := countCensusRequests(t, r, fake, func() error { return r.sweepGitHubReadiness(ctx) })
			t.Logf("%s: %d GraphQL requests (%d merge-queue reads, %d list pages, %d reads by number), %d REST requests",
				tc.name, got.graphQL, got.queue, got.list, got.byNumber, got.rest)
			if got.graphQL != tc.graphQL || got.queue != 0 || got.byNumber != tc.byNumber || got.rest != tc.rest {
				t.Errorf("the census sent %d GraphQL requests (%d merge-queue reads, %d reads by number) and %d REST requests, want %d with no merge-queue read, %d by number and %d REST",
					got.graphQL, got.queue, got.byNumber, got.rest, tc.graphQL, tc.byNumber, tc.rest)
			}
			if fake.spelling != "" {
				for i, scope := range got.numberScopes {
					if scope != fake.spelling {
						t.Errorf("read by number %d named %s, want GitHub's spelling %s", i+1, scope, fake.spelling)
					}
				}
				for i, scope := range got.scopes[min(1, len(got.scopes)):] {
					if scope != fake.spelling {
						t.Errorf("GraphQL request %d named %s after GitHub answered the spelling %s", i+2, scope, fake.spelling)
					}
				}
			}
			var complete bool
			if err := r.pool.QueryRow(ctx, `select github_readiness_complete_at is not null
				from merge_window_repositories where repo = 'acme/widgets'`).Scan(&complete); err != nil || complete != tc.complete {
				t.Errorf("coverage recorded = %t, want %t: %v", complete, tc.complete, err)
			}
		})
	}
}

// TestGitHubReadinessCensusRefusesAFirstPageWithNoDefaultBranchTip: GitHub answers the census's
// first page with no default branch, or with a default branch that has no tip. The census fails
// and records no coverage, as the merge-queue read that it replaced refused such an answer.
//
// Fails where the census takes its default branch from anything other than its own first page.
func TestGitHubReadinessCensusRefusesAFirstPageWithNoDefaultBranchTip(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ref  any
	}{
		{"no default branch", nil},
		{"no tip", map[string]any{"name": "main", "target": nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			pull := readinessTestPull("MERGEABLE", "base")
			fake.mu.Lock()
			fake.reply = func(w http.ResponseWriter, _, query string) bool {
				if !strings.Contains(query, "pullRequests(states:OPEN") {
					return false
				}
				mustEncode(t, w, map[string]any{"data": map[string]any{"rateLimit": map[string]any{"cost": 1},
					"repository": map[string]any{"nameWithOwner": "acme/widgets", "defaultBranchRef": tc.ref, "pullRequests": map[string]any{
						"pageInfo": map[string]any{"hasNextPage": false}, "totalCount": 1, "nodes": []any{pull}}}}})
				return true
			}
			fake.mu.Unlock()
			if err := r.sweepGitHubReadiness(ctx); err == nil || !strings.Contains(err.Error(), "default branch") {
				t.Errorf("the census returned %v; want it to refuse a first page with no default branch tip", err)
			}
			var complete bool
			if err := r.pool.QueryRow(ctx, `select github_readiness_complete_at is not null
				from merge_window_repositories where repo = 'acme/widgets'`).Scan(&complete); err != nil || complete {
				t.Errorf("coverage recorded = %t, want false: %v", complete, err)
			}
		})
	}
}

// countCensusRequests runs census and counts the requests the fake received while it ran.
func countCensusRequests(t *testing.T, r *WindowReconcile, fake *windowTestGitHub, census func() error) censusRequests {
	t.Helper()
	var mu sync.Mutex
	var got censusRequests
	fake.mu.Lock()
	fake.readinessQueryTime = func(scope, query string) {
		mu.Lock()
		defer mu.Unlock()
		got.graphQL++
		got.scopes = append(got.scopes, scope)
		switch {
		case strings.Contains(query, "mergeQueue"):
			got.queue++
		case strings.Contains(query, "pullRequests(states:OPEN"):
			got.list++
		case strings.Contains(query, "pullRequest(number:"):
			got.byNumber++
			got.numberScopes = append(got.numberScopes, scope)
		}
	}
	fake.mu.Unlock()
	before := fake.requests.Load()
	if err := census(); err != nil {
		t.Errorf("census: %v", err)
	}
	fake.mu.Lock()
	fake.readinessQueryTime = nil
	fake.mu.Unlock()
	mu.Lock()
	defer mu.Unlock()
	got.rest = fake.requests.Load() - before - got.graphQL
	return got
}
