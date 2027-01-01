package delivery

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// GitHub's own conflict result decides no readiness: the git worker answers the conflict with main
// and the required checks count at the head. Whatever GitHub answers for mergeability or its test
// merge commit - UNKNOWN, a test merge on an older base or head, no answer, a malformed one - the
// sweep covers the pull request with its review, rules and head checks, owes it no read again
// (no retry in its fence), and leaves its sibling covered too. GitHub's answer is kept as an
// observation: UNKNOWN where it did not answer MERGEABLE at this head and base.
func TestGitHubReadinessCoversAPullRequestWhateverGitHubsConflictResult(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"explicit_unknown", "pending_merge", "newer_pending", "stale_test_merge", "stale_test_merge_wrong_head", "omitted_mergeability", "omitted_merge", "missing_parents", "malformed_merge"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			subject := readinessTestPull("MERGEABLE", "base")
			subject["potentialMergeCommit"] = nil
			sibling := readinessTestPull("MERGEABLE", "base")
			sibling["number"], sibling["headRefOid"] = 8, "head-8"
			sibling["potentialMergeCommit"] = map[string]any{"oid": "merge-8",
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
			if err := r.sweepGitHubReadiness(ctx); err != nil {
				t.Errorf("GitHub's conflict result left the readiness sweep incomplete: %v", err)
			}
			var subjectFacts, siblingFacts *mergewindow.GitHubReadiness
			var retry *bool
			var complete bool
			if err := r.pool.QueryRow(ctx, `select
				(select github_readiness from pull_request_window_facts where repo='acme/widgets' and number=7),
				(select github_readiness from pull_request_window_facts where repo='acme/widgets' and number=8),
				(select (github_readiness_fence->>'retry')::boolean from pull_request_window_facts where repo='acme/widgets' and number=7),
				github_readiness_complete_at > $1 from merge_window_repositories where repo='acme/widgets'`, seeded).
				Scan(&subjectFacts, &siblingFacts, &retry, &complete); err != nil {
				t.Fatal(err)
			}
			if subjectFacts == nil || subjectFacts.Head != "head-7" || subjectFacts.Conflict != "UNKNOWN" || subjectFacts.HeadChecks == nil ||
				subjectFacts.Rules == nil || subjectFacts.Review != "APPROVED" {
				t.Fatalf("the pull request did not keep its facts beside GitHub's conflict result: %+v", subjectFacts)
			}
			if retry != nil && *retry {
				t.Fatal("GitHub's conflict result owed the pull request another read")
			}
			if siblingFacts == nil || siblingFacts.Head != "head-8" || siblingFacts.Conflict != "MERGEABLE" || !complete {
				t.Fatalf("the sibling or its repository was left uncovered: readiness=%+v complete=%t", siblingFacts, complete)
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
				// GitHub's answer omits #101's review decision, a fact that counts, so the read leaves
				// #101 uncovered. (GitHub's conflict result counts for nothing.)
				delete(fake.pulls[100], "reviewDecision")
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
			wantComplete := change == "close" || change == "close_and_open" || change == "merge_to_base" || change == "base_moves_before_retry"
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
