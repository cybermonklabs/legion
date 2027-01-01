package delivery

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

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
			seeded := seedReadinessCoverage(t, r)
			err := r.sweepGitHubReadiness(ctx)
			wantComplete := kind != "stale_test_merge_wrong_head" && kind != "omitted_mergeability" &&
				kind != "omitted_merge" && kind != "missing_parents" && kind != "malformed_merge"
			if (err == nil) != wantComplete {
				t.Errorf("readiness sweep complete = %t, want %t: %v", err == nil, wantComplete, err)
			}
			var pending, ready *mergewindow.GitHubReadiness
			var complete bool
			if err := r.pool.QueryRow(ctx, `select
				(select github_readiness from pull_request_window_facts where repo='acme/widgets' and number=7),
				(select github_readiness from pull_request_window_facts where repo='acme/widgets' and number=8),
				github_readiness_complete_at > $1 from merge_window_repositories where repo='acme/widgets'`, seeded).
				Scan(&pending, &ready, &complete); err != nil {
				t.Fatal(err)
			}
			if pending == nil || pending.Head != "head-7" || pending.Conflict != "UNKNOWN" || pending.MergeCommit != "" ||
				pending.MergeabilityPending != wantComplete || pending.MergeChecks != nil || pending.HeadChecks == nil ||
				pending.Rules == nil || pending.Review != "APPROVED" {
				t.Fatalf("pending pull request did not retain its independent observations: %+v", pending)
			}
			if ready == nil || ready.Head != "head-8" || ready.Conflict != "MERGEABLE" || ready.MergeChecks == nil || !complete && wantComplete {
				t.Fatalf("the ready sibling or its repository was left uncovered: readiness=%+v complete=%t", ready, complete)
			}
			if !wantComplete && complete {
				t.Fatal("omitted evidence renewed the repository completion clock")
			}
		})
	}
}

func TestGitHubReadinessCensusConfirmsMembershipAfterChurn(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"close", "close_and_open", "merge_to_base", "uncovered_absent_from_confirmation", "count_changes_during_confirmation", "stale_head_retry", "stale_branch_retry", "base_moves_before_retry"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			fake.pulls = nil
			for n := 1; n <= 102; n++ {
				fake.pulls = append(fake.pulls, readinessCensusTestPull(n))
			}
			if change == "close" {
				delete(fake.pulls[0], "mergeable")
				fake.direct[1] = maps.Clone(fake.pulls[0])
				fake.direct[1]["state"] = "CLOSED"
			}
			churnPage := 2
			if change == "uncovered_absent_from_confirmation" {
				delete(fake.pulls[100], "mergeable")
				churnPage = 4
			}
			if change == "count_changes_during_confirmation" {
				churnPage = 4
			}
			pageReads := 0
			fake.readinessQueryTime = func(_, query string) {
				if !strings.Contains(query, "pullRequests(states:OPEN") {
					if change == "base_moves_before_retry" && pageReads == 4 && strings.Contains(query, "pullRequest(number:") {
						fake.mu.Lock()
						fake.pulls[0]["baseRef"] = map[string]any{"target": map[string]any{"oid": "new-base"}}
						fake.mu.Unlock()
					}
					return
				}
				pageReads++
				if pageReads != churnPage {
					return
				}
				fake.mu.Lock()
				defer fake.mu.Unlock()
				fake.pulls = fake.pulls[1:]
				switch change {
				case "close_and_open", "uncovered_absent_from_confirmation":
					fake.pulls = append(fake.pulls, readinessCensusTestPull(103))
				case "merge_to_base":
					for _, p := range fake.pulls {
						p["baseRef"] = map[string]any{"target": map[string]any{"oid": "new-base"}}
					}
				case "stale_head_retry":
					fake.direct[2] = maps.Clone(fake.pulls[0])
					fake.pulls[0]["headRefOid"] = "new-head-2"
				case "stale_branch_retry":
					fake.pulls[0]["headRefOid"] = "new-head-2"
					fake.direct[2] = maps.Clone(fake.pulls[0])
					fake.direct[2]["baseRefName"] = "old-branch"
				case "base_moves_before_retry":
					fake.pulls[0]["headRefOid"] = "new-head-2"
				}
			}
			seeded := seedReadinessCoverage(t, r)
			err := r.sweepGitHubReadiness(ctx)
			// A pull request that closes during the confirming read moves the open count; the confirming
			// read runs again and, with the count still, confirms the full read (INFRA-8862).
			wantComplete := change == "close" || change == "close_and_open" || change == "merge_to_base" || change == "base_moves_before_retry" ||
				change == "count_changes_during_confirmation"
			if wantComplete && err != nil || !wantComplete && !errors.Is(err, errReadinessIncomplete) {
				t.Errorf("sweep error = %v, want completion %t", err, wantComplete)
			}
			last, wantCovered := 102, 101
			if change == "close_and_open" {
				last, wantCovered = 103, 102
			}
			var covered int
			var complete bool
			if err := r.pool.QueryRow(ctx, `select
				(select count(*) from pull_request_window_facts where repo='acme/widgets' and number between 2 and $1
					and github_readiness->>'head' = case when $2='base_moves_before_retry' and number=2
						then 'new-head-2' else 'head-' || number end),
				github_readiness_complete_at > $3 from merge_window_repositories where repo='acme/widgets'`, last, change, seeded).
				Scan(&covered, &complete); err != nil {
				t.Fatal(err)
			}
			if complete != wantComplete || wantComplete && covered != wantCovered {
				t.Fatalf("covered %d of %d open subjects, completion clock renewed=%t, want %t", covered, wantCovered, complete, wantComplete)
			}
			if change == "merge_to_base" {
				var observedBase string
				if err := r.pool.QueryRow(ctx, `select github_readiness->>'base' from pull_request_window_facts
					where repo='acme/widgets' and number=2`).Scan(&observedBase); err != nil || observedBase != "base" {
					t.Fatalf("confirmation reread a pull request with the same head and target branch: observed base=%q, %v", observedBase, err)
				}
			}
			if change == "base_moves_before_retry" {
				var observedBase string
				if err := r.pool.QueryRow(ctx, `select github_readiness->>'base' from pull_request_window_facts
					where repo='acme/widgets' and number=2`).Scan(&observedBase); err != nil || observedBase != "new-base" {
					t.Fatalf("the reread did not record the moved target base: %q, %v", observedBase, err)
				}
			}
		})
	}
}

// TestGitHubReadinessCompletesThroughConfirmationChurn: in cybermonklabs/legion on 2027-01-01 about
// three pull requests opened or closed each minute, and a read whose confirming read saw the open
// count move threw away its whole full read; 29 of 61 reads ended so (INFRA-8862). Here a pull
// request opens during every confirming read. The full read runs once, the confirming read runs
// windowReadinessConfirmations times, each pull request only the last confirming read names is read
// on its own, and the first completion is recorded. A list that moved may have missed a pull request,
// so #900, open in Dispatch with facts from before this read and named by no list of GitHub's, is made
// unread. The control "confirmed" has no churn: the read completes and #900 keeps its facts.
func TestGitHubReadinessCompletesThroughConfirmationChurn(t *testing.T) {
	t.Parallel()
	for _, churn := range []bool{true, false} {
		name := "confirmed"
		if churn {
			name = "opens_during_every_confirmation"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			fake.pulls = nil
			for n := 1; n <= 102; n++ {
				fake.pulls = append(fake.pulls, readinessCensusTestPull(n))
			}
			fake.mu.Unlock()
			if _, err := r.pool.Exec(ctx, `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state)
				values ('acme/widgets', 900, 'head-900', 'branch-900', 'main', 'open');
				insert into pull_request_window_facts (repo, number, head_sha, github_readiness)
				values ('acme/widgets', 900, 'head-900', jsonb_build_object('head', 'head-900', 'base_ref', 'main', 'base', 'base',
					'review', 'APPROVED', 'conflict', 'MERGEABLE', 'rules', null, 'head_checks', null, 'merge_checks', null,
					'read_at', $1::timestamptz))`, windowTestStart.Add(-24*time.Hour)); err != nil {
				t.Fatal(err)
			}
			clearReadinessCoverage(t, r)
			full, confirmationPages, next := 0, 0, 103
			fake.readinessQueryTime = func(_, query string) {
				if !strings.Contains(query, "pullRequests(states:OPEN") {
					return
				}
				if strings.Contains(query, "potentialMergeCommit") {
					full++
					return
				}
				confirmationPages++
				if churn && confirmationPages%2 == 0 {
					fake.mu.Lock()
					fake.pulls = append(fake.pulls, readinessCensusTestPull(next))
					next++
					fake.mu.Unlock()
				}
			}
			err := r.sweepGitHubReadiness(ctx)
			if churn && !errors.Is(err, errReadinessIncomplete) || !churn && err != nil {
				t.Errorf("sweep error = %v; want incomplete only where membership moved during every confirming read", err)
			}
			wantConfirmations := 1
			if churn {
				wantConfirmations = windowReadinessConfirmations
			}
			if full != 2 || confirmationPages != 2*wantConfirmations {
				t.Errorf("the sweep read %d full pages and %d confirming pages, want 2 full pages (one full read) and %d confirming pages",
					full, confirmationPages, 2*wantConfirmations)
			}
			if readinessCoverage(t, r) == nil {
				t.Fatal("the sweep recorded no first readiness completion")
			}
			var opened int
			if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_window_facts
				where repo = 'acme/widgets' and number between 103 and $1 and github_readiness->>'head' = 'head-' || number`, next-1).
				Scan(&opened); err != nil || opened != next-103 {
				t.Fatalf("read %d of the %d pull requests only the confirming read named: %v", opened, next-103, err)
			}
			var review, conflict string
			var invalidated bool
			if err := r.pool.QueryRow(ctx, `select github_readiness->>'review', github_readiness->>'conflict', github_readiness_invalidated_at is not null
				from pull_request_window_facts where repo = 'acme/widgets' and number = 900`).Scan(&review, &conflict, &invalidated); err != nil {
				t.Fatal(err)
			}
			if unread := review == "" && conflict == "UNKNOWN" && invalidated; unread != churn {
				t.Fatalf("#900, listed by no read, has review %q, conflict %q, invalidated %t; want it unread only where membership moved during every confirming read",
					review, conflict, invalidated)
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
