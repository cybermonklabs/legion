package delivery

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestGitHubReadinessPendingMergeLeavesOtherPullRequestsCovered(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"explicit_unknown", "pending_merge", "newer_pending", "stale_test_merge", "stale_test_merge_wrong_head", "omitted_mergeability", "omitted_merge", "missing_parents", "malformed_merge"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			subject := readinessTestPull("MERGEABLE", "base")
			subject["potentialMergeCommit"] = nil
			sibling := readinessTestPull("MERGEABLE", "base")
			sibling["number"], sibling["headRefOid"] = 8, "head-8"
			sibling["potentialMergeCommit"] = map[string]any{"oid": "merge-8", "statusCheckRollup": nil,
				"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": "head-8"}}}}
			fake.pulls = []map[string]any{subject, sibling}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			nameOpenReadinessPulls(t, r)
			switch kind {
			case "explicit_unknown", "newer_pending":
				subject["mergeable"] = "UNKNOWN"
			case "stale_test_merge", "stale_test_merge_wrong_head":
				merge := readinessTestPull("MERGEABLE", "previous-base")["potentialMergeCommit"].(map[string]any)
				if kind == "stale_test_merge_wrong_head" {
					parents := merge["parents"].(map[string]any)["nodes"].([]any)
					parents[1] = map[string]any{"oid": "previous-head"}
				}
				subject["potentialMergeCommit"] = merge
				subject["baseRefOid"] = "previous-base"
			case "omitted_mergeability":
				delete(subject, "mergeable")
			case "omitted_merge":
				delete(subject, "potentialMergeCommit")
			case "missing_parents":
				subject["potentialMergeCommit"] = map[string]any{"oid": "wrong", "parents": map[string]any{"nodes": []any{}}}
			case "malformed_merge":
				subject["potentialMergeCommit"] = "not a commit object"
			}
			if kind == "newer_pending" {
				if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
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
			wantPending := kind != "stale_test_merge_wrong_head" && kind != "omitted_mergeability" &&
				kind != "omitted_merge" && kind != "missing_parents" && kind != "malformed_merge"
			if !errors.Is(err, errReadinessIncomplete) {
				t.Errorf("a sweep without GitHub's answer about #7 returned %v, want it incomplete", err)
			}
			var pending, ready *mergewindow.GitHubReadiness
			var complete, pendingOwed, readyOwed bool
			if err := r.pool.QueryRow(ctx, `select
				(select github_readiness from pull_request_window_facts where repo='acme/widgets' and number=7),
				(select github_readiness from pull_request_window_facts where repo='acme/widgets' and number=8),
				(select github_readiness_fence->>'retry' = 'true' from pull_request_window_facts where repo='acme/widgets' and number=7),
				(select coalesce(github_readiness_fence->>'retry' = 'true', false) from pull_request_window_facts where repo='acme/widgets' and number=8),
				github_readiness_complete_at is not null from merge_window_repositories where repo='acme/widgets'`).
				Scan(&pending, &ready, &pendingOwed, &readyOwed, &complete); err != nil {
				t.Fatal(err)
			}
			if pending == nil || pending.Head != "head-7" || pending.Conflict != "UNKNOWN" || pending.MergeCommit != "" ||
				pending.MergeabilityPending != wantPending || pending.MergeChecks != nil || pending.HeadChecks == nil ||
				pending.Rules == nil || pending.Review != "APPROVED" {
				t.Fatalf("pending pull request did not retain its independent observations: %+v", pending)
			}
			if ready == nil || ready.Head != "head-8" || ready.Conflict != "MERGEABLE" || ready.MergeChecks == nil || readyOwed {
				t.Fatalf("the ready sibling was left uncovered: readiness=%+v owed=%t", ready, readyOwed)
			}
			if !pendingOwed || complete {
				t.Fatalf("without GitHub's answer another read is owed=%t and the repository is complete=%t, want true and false", pendingOwed, complete)
			}
		})
	}
}

// TestGitHubReadinessCensusConfirmsMembershipAfterChurn changes GitHub's answers after the sweep's
// third query of 20.
func TestGitHubReadinessCensusConfirmsMembershipAfterChurn(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"close", "close_and_open", "merge_to_base", "uncovered", "unanswered"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = nil
			for n := 1; n <= 102; n++ {
				fake.pulls = append(fake.pulls, readinessCensusTestPull(n))
			}
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			nameOpenReadinessPulls(t, r)
			if _, err := r.pool.Exec(ctx, `update pull_request_heads set pull_repository_id = 300, pull_request_id = 1000 + number`); err != nil {
				t.Fatal(err)
			}
			batches := 0
			fake.readinessQueryTime = func(_, query string) {
				if !strings.Contains(query, "pullRequest(number:$n0)") {
					return
				}
				batches++
				if batches != 4 {
					return
				}
				fake.mu.Lock()
				defer fake.mu.Unlock()
				last := fake.pulls[101]
				switch change {
				case "close", "close_and_open":
					last["state"], last["fullDatabaseId"] = "CLOSED", "1102"
					last["repository"] = map[string]any{"fullDatabaseId": "300"}
				case "merge_to_base":
					for _, p := range fake.pulls {
						p["baseRef"] = map[string]any{"target": map[string]any{"oid": "new-base"}}
					}
				case "uncovered":
					delete(last, "mergeable")
				case "unanswered":
					fake.omitDirect = map[int]bool{102: true}
				}
				if change == "close_and_open" {
					fake.pulls = append(fake.pulls, readinessCensusTestPull(103))
				}
			}
			err := r.sweepGitHubReadiness(ctx)
			wantComplete := change != "uncovered" && change != "unanswered"
			if wantComplete && err != nil || !wantComplete && !errors.Is(err, errReadinessIncomplete) {
				t.Errorf("sweep error = %v, want completion %t", err, wantComplete)
			}
			if batches != 6 {
				t.Errorf("the sweep of 102 named pull requests sent %d queries by number, want 6", batches)
			}
			wantCovered := 101
			if change == "merge_to_base" {
				wantCovered = 102
			}
			if change == "close_and_open" {
				seedWindowHead(t, ctx, r.pool, "acme/widgets", 103, "main")
				if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha) values ('acme/widgets', 103, 'head-103')`); err != nil {
					t.Fatal(err)
				}
				nameOpenReadinessPulls(t, r)
				if err := r.refreshGitHubReadiness(ctx); err != nil {
					t.Fatal(err)
				}
				wantCovered = 102
			}
			var covered int
			var complete bool
			var first, last *string
			if err := r.pool.QueryRow(ctx, `select
				(select count(*) from pull_request_window_facts where repo='acme/widgets'
					and github_readiness->>'head' = 'head-' || number and github_readiness->>'conflict' = 'UNKNOWN'
					and (number <> 102 or $1 <> 'uncovered')),
				github_readiness_complete_at is not null,
				(select github_readiness->>'base' from pull_request_window_facts where repo='acme/widgets' and number=2),
				(select github_readiness->>'base' from pull_request_window_facts where repo='acme/widgets' and number=102)
				from merge_window_repositories where repo='acme/widgets'`, change).
				Scan(&covered, &complete, &first, &last); err != nil {
				t.Fatal(err)
			}
			if complete != wantComplete || covered != wantCovered {
				t.Fatalf("covered %d of %d open subjects, completion clock set=%t, want %t", covered, wantCovered, complete, wantComplete)
			}
			if change == "merge_to_base" && (first == nil || *first != "base" || last == nil || *last != "new-base") {
				t.Fatalf("the sweep recorded the bases %v and %v, want base before the change and new-base after it", first, last)
			}
		})
	}
}

func readinessCensusTestPull(n int) map[string]any {
	pull := windowTestPull(n, "main")
	pull["reviewDecision"], pull["mergeable"] = "REVIEW_REQUIRED", "UNKNOWN"
	pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
	return pull
}
