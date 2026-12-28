package delivery

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestGitHubReadinessPendingMergeLeavesOtherPullRequestsCovered(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"explicit_unknown", "pending_merge", "newer_pending", "stale_test_merge", "omitted_mergeability", "omitted_merge", "malformed_merge"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			subject := readinessTestPull("MERGEABLE", "base")
			subject["potentialMergeCommit"] = nil
			sibling := readinessTestPull("MERGEABLE", "base")
			sibling["number"], sibling["headRefOid"] = 8, "head-8"
			sibling["potentialMergeCommit"] = map[string]any{"oid": "merge-8", "readinessMerge": nil,
				"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": "head-8"}}}}
			fake.pulls = []map[string]any{subject, sibling}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "explicit_unknown", "newer_pending":
				subject["mergeable"] = "UNKNOWN"
			case "stale_test_merge":
				subject["potentialMergeCommit"] = readinessTestPull("MERGEABLE", "previous-base")["potentialMergeCommit"]
				subject["baseRefOid"] = "previous-base"
			case "omitted_mergeability":
				delete(subject, "mergeable")
			case "omitted_merge":
				delete(subject, "potentialMergeCommit")
			case "malformed_merge":
				subject["potentialMergeCommit"] = map[string]any{"oid": "wrong", "parents": map[string]any{"nodes": []any{}}}
			}
			if kind == "newer_pending" {
				if err := r.sweepGitHubReadiness(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness = jsonb_set(
					github_readiness, '{read_at}', to_jsonb(clock_timestamp() + interval '1 minute')) where repo='acme/widgets' and number=7`); err != nil {
					t.Fatal(err)
				}
				subject["mergeable"] = "MERGEABLE"
				subject["potentialMergeCommit"] = readinessTestPull("MERGEABLE", "base")["potentialMergeCommit"]
			}
			err := r.sweepGitHubReadiness(ctx)
			wantComplete := kind != "omitted_mergeability" && kind != "omitted_merge" && kind != "malformed_merge"
			if (err == nil) != wantComplete {
				t.Errorf("readiness sweep complete = %t, want %t: %v", err == nil, wantComplete, err)
			}
			var pending, ready *mergewindow.GitHubReadiness
			var complete bool
			if err := r.pool.QueryRow(ctx, `select
				(select github_readiness from pull_request_window_facts where repo='acme/widgets' and number=7),
				(select github_readiness from pull_request_window_facts where repo='acme/widgets' and number=8),
				github_readiness_complete_at is not null from merge_window_repositories where repo='acme/widgets'`).
				Scan(&pending, &ready, &complete); err != nil {
				t.Fatal(err)
			}
			if pending == nil || pending.Head != "head-7" || pending.Conflict != "UNKNOWN" || pending.MergeCommit != "" ||
				pending.MergeChecks != nil || pending.HeadChecks == nil || pending.Rules == nil || pending.Review != "APPROVED" {
				t.Fatalf("pending pull request did not retain its independent observations: %+v", pending)
			}
			if ready == nil || ready.Head != "head-8" || ready.Conflict != "MERGEABLE" || ready.MergeChecks == nil || !complete && wantComplete {
				t.Fatalf("the ready sibling or its repository was left uncovered: readiness=%+v complete=%t", ready, complete)
			}
			if !wantComplete && complete {
				t.Fatal("omitted evidence set the repository completion clock")
			}
		})
	}
}

func TestGitHubReadinessCensusConfirmsMembershipAfterChurn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	fake.pulls = nil
	for n := 1; n <= 102; n++ {
		pull := windowTestPull(n, "main")
		pull["reviewDecision"], pull["mergeable"] = "REVIEW_REQUIRED", "UNKNOWN"
		pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
		fake.pulls = append(fake.pulls, pull)
	}
	delete(fake.pulls[0], "mergeable")
	reads := 0
	fake.readinessQueryTime = func(_, query string) {
		if !strings.Contains(query, "pullRequests(states:OPEN") {
			return
		}
		reads++
		if reads == 2 {
			fake.mu.Lock()
			fake.pulls = fake.pulls[1:]
			fake.mu.Unlock()
		}
	}
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatalf("closing the first PR during the census stopped coverage: %v", err)
	}
	var covered int
	var complete bool
	if err := r.pool.QueryRow(ctx, `select
		(select count(*) from pull_request_window_facts where repo='acme/widgets' and number between 2 and 102
			and github_readiness->>'head' = 'head-' || number),
		github_readiness_complete_at is not null from merge_window_repositories where repo='acme/widgets'`).Scan(&covered, &complete); err != nil || covered != 101 || !complete {
		t.Fatalf("after the close, covered %d of 101 open subjects, complete=%t: %v", covered, complete, err)
	}
}

func TestGitHubReadinessCensusRejectsIncompleteMembership(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"truncated", "omitted_pagination", "repeated"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			pull := readinessTestPull("CONFLICTING", "base")
			fake.reply = func(w http.ResponseWriter, _, query string) bool {
				if !strings.Contains(query, "pullRequests(states:OPEN") {
					return false
				}
				page := map[string]any{"hasNextPage": false}
				nodes := []any{pull}
				total := 2
				switch kind {
				case "omitted_pagination":
					total = 1
					delete(page, "hasNextPage")
				case "repeated":
					nodes = append(nodes, pull)
				}
				mustEncode(t, w, map[string]any{"data": map[string]any{"rateLimit": map[string]any{"cost": 1},
					"repository": map[string]any{"nameWithOwner": "acme/widgets", "pullRequests": map[string]any{
						"pageInfo": page, "totalCount": total, "nodes": nodes}}}})
				return true
			}
			if err := r.sweepGitHubReadiness(ctx); err == nil {
				t.Errorf("the census accepted %s membership", kind)
			}
			var complete bool
			if err := r.pool.QueryRow(ctx, `select github_readiness_complete_at is not null from merge_window_repositories
				where repo='acme/widgets'`).Scan(&complete); err != nil || complete {
				t.Fatal(fmt.Errorf("%s membership stamped coverage=%t: %v", kind, complete, err))
			}
		})
	}
}
