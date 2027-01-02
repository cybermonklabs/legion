package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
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
			if kind == "stale_test_merge" {
				// A test merge of the head on an older commit of the default branch is GitHub's conflict
				// result there (TestAReadThatGetsATestMergeOfAnOlderBaseKeepsGitHubsConflictResultThere).
				if pending == nil || pending.Head != "head-7" || pending.Conflict != "MERGEABLE" || pending.Base != "previous-base" ||
					!pending.BaseBehindRead || pending.MergeCommit != "test-merge" || pending.MergeabilityPending || pending.MergeChecks == nil ||
					pending.HeadChecks == nil || pending.Rules == nil || pending.Review != "APPROVED" {
					t.Fatalf("the read did not keep the conflict result of the older test merge: %+v", pending)
				}
				// The tip of main that the task readiness keeps is the one the read saw, not the
				// test merge's older base.
				var tip string
				if err := r.pool.QueryRow(ctx, `select sha from workflow_task_readiness_base_tips
					where repo = 'acme/widgets' and base_ref = 'main'`).Scan(&tip); err != nil || tip != "base" {
					t.Fatalf("the read recorded %q as the tip of main (%v), want the tip it read: base", tip, err)
				}
			} else if pending == nil || pending.Head != "head-7" || pending.Conflict != "UNKNOWN" || pending.MergeCommit != "" ||
				pending.MergeabilityPending != wantComplete || pending.MergeChecks != nil || pending.HeadChecks == nil ||
				pending.Rules == nil || pending.Review != "APPROVED" {
				t.Fatalf("pending pull request did not retain its independent observations: %+v", pending)
			}
			if ready == nil || ready.Head != "head-8" || ready.Conflict != "MERGEABLE" || ready.MergeChecks == nil || !complete {
				t.Fatalf("the ready sibling or its repository was left uncovered: readiness=%+v completion renewed=%t", ready, complete)
			}
		})
	}
}

func TestGitHubReadinessRepairsAnOwedPendingCandidate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newReadinessTestReconcile(t)
	pending := readinessTestPull("MERGEABLE", "base")
	pending["potentialMergeCommit"] = nil
	fake.pulls = []map[string]any{pending}
	primeReadiness(t, r)
	fake.direct[7] = readinessTestPull("MERGEABLE", "base")
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readGitHubReadinessTest(t, r)["mergeability_pending"]; got != true {
		t.Fatalf("the fresh pending observation was read again before its retry was due: %v", got)
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set github_readiness = jsonb_set(
		github_readiness, '{read_at}', to_jsonb(clock_timestamp() - interval '6 minutes')),
		github_readiness_fence = jsonb_set(github_readiness_fence, '{retry_at}',
			to_jsonb(clock_timestamp() - interval '6 minutes'), false)
		where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	listed := fake.listReads
	if _, err := r.refreshGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readGitHubReadinessTest(t, r)["conflict"]; got != "MERGEABLE" {
		t.Errorf("the pending candidate is still unread after its retry became due: %v", got)
	}
	if fake.listReads != listed {
		t.Errorf("the pending candidate caused a repository census")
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
			if !complete || wantComplete && covered != wantCovered {
				t.Fatalf("covered %d of %d open subjects, completion clock renewed=%t, want renewed", covered, wantCovered, complete)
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

// TestGitHubReadinessCompletesThroughConfirmationChurn: in a repository where about three pull
// requests open or close each minute, a confirming read often sees the open count move. Such a read
// must keep its full read, and must renew a completion the repository already has. Here a pull request
// opens during every confirming read: the full read runs once, the confirming read runs
// windowReadinessConfirmations times, each pull request only a confirming read names is read on its
// own, and the completion clock is renewed, or recorded where the repository has none. A list that
// moved may have missed a pull request, so each open pull request that no read of this sweep answered
// is made unread: #900, which an earlier read judged ready, and #901, which GitHub marked ready for
// review after Dispatch recorded it as a draft, with the event still on its way. #901 is then judged
// as a pull request that is not a draft, whose facts are unread, not left out as a draft: a draft
// is no holder of a lower pull request. The control "confirmed" has no churn: #900 stays ready and
// #901 a draft.
//
// Fails where a read of a repository that already has a completion renews it only with every
// membership confirmed, or where a pull request made unread keeps its draft flag.
func TestGitHubReadinessCompletesThroughConfirmationChurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		churn, first bool
	}{
		{"confirmed", false, false},
		{"opens_during_every_confirmation", true, false},
		{"opens_during_every_confirmation_first_read", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			const repo = "acme/widgets"
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base"), readyReadinessPull(900), readyReadinessPull(901)}
			fake.readinessBranchRules = []any{map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}}}
			seedWindowHead(t, ctx, r.pool, repo, 900, "main")
			seedWindowHead(t, ctx, r.pool, repo, 901, "main")
			primeReadiness(t, r)
			if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set draft = true where repo = $1 and number = 901`, repo); err != nil {
				t.Fatal(err)
			}
			if _, _, got := readinessVerdicts(t, r); !got[900].Ready || got[901].Ready || got[901].Reason != "a draft pull request" {
				t.Fatalf("control: before the read #900 is %+v and #901 is %+v; want #900 ready and #901 a draft", got[900], got[901])
			}
			before := seedReadinessCoverage(t, r)
			if tc.first {
				clearReadinessCoverage(t, r)
			}
			fake.mu.Lock()
			fake.pulls = nil
			bases := make([]string, 0, 102)
			for n := 1; n <= 102; n++ {
				fake.pulls = append(fake.pulls, readinessCensusTestPull(n))
				bases = append(bases, "main")
			}
			fake.mu.Unlock()
			seedCensusHeads(t, r, repo, bases)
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
				if tc.churn && confirmationPages%2 == 0 {
					fake.mu.Lock()
					fake.pulls = append(fake.pulls, readinessCensusTestPull(next))
					fake.direct[next] = fake.pulls[len(fake.pulls)-1]
					fake.rest[next] = windowRESTPullAt(next, "the work", "main", fmt.Sprintf("head-%d", next))
					next++
					fake.mu.Unlock()
				}
			}
			err := r.sweepGitHubReadiness(ctx)
			if tc.churn && !errors.Is(err, errReadinessIncomplete) || !tc.churn && err != nil {
				t.Errorf("sweep error = %v; want incomplete only where membership moved during every confirming read", err)
			}
			wantConfirmations := 1
			if tc.churn {
				wantConfirmations = windowReadinessConfirmations
			}
			if full != 2 || confirmationPages != 2*wantConfirmations {
				t.Errorf("the sweep read %d full pages and %d confirming pages, want 2 full pages (one full read) and %d confirming pages",
					full, confirmationPages, 2*wantConfirmations)
			}
			if !readinessCoverageRenewed(t, r, before) {
				t.Fatalf("the sweep left the completion clock at %v, want one after %v", readinessCoverage(t, r), before)
			}
			var opened int
			if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_window_facts
				where repo = $1 and number between 103 and $2 and github_readiness->>'head' = 'head-' || number`, repo, next-1).
				Scan(&opened); err != nil || opened != next-103 {
				t.Fatalf("read %d of the %d pull requests only the confirming read named: %v", opened, next-103, err)
			}
			_, pulls, got := readinessVerdicts(t, r)
			if tc.churn {
				if got[900].Ready || got[900].Unread == "" {
					t.Errorf("#900, which no read of this sweep answered, is %+v; want it unread, not ready from the earlier read", got[900])
				}
				if pulls[901].Draft || got[901].Ready || got[901].Unread == "" {
					t.Errorf("#901, which no read of this sweep answered, is a draft=%t with %+v; want it no draft, its facts unread", pulls[901].Draft, got[901])
				}
			} else if !got[900].Ready || got[901].Reason != "a draft pull request" {
				t.Errorf("with the membership confirmed #900 is %+v and #901 %+v; want them as before the read", got[900], got[901])
			}
			var draft *bool
			if err := r.pool.QueryRow(ctx, `select draft from pull_request_window_facts where repo = $1 and number = 901`, repo).Scan(&draft); err != nil {
				t.Fatal(err)
			}
			if (draft == nil) != tc.churn {
				t.Errorf("#901's stored draft flag is %v; want it unknown only where membership moved during every confirming read", draft)
			}
		})
	}
}

func readyReadinessPull(n int) map[string]any {
	p := readinessTestPull("MERGEABLE", "base")
	head := fmt.Sprintf("head-%d", n)
	p["number"], p["headRefOid"], p["headRefName"] = n, head, fmt.Sprintf("branch-%d", n)
	p["potentialMergeCommit"] = map[string]any{"oid": fmt.Sprintf("merge-%d", n), "statusCheckRollup": nil,
		"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": head}}}}
	return p
}

func readinessVerdicts(t *testing.T, r *WindowReconcile) (string, map[int]mergewindow.PullRequest, map[int]mergewindow.Readiness) {
	t.Helper()
	ctx := t.Context()
	s, err := NewAttributor().LoadEveryWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
	if err != nil {
		t.Fatal(err)
	}
	pulls, got := map[int]mergewindow.PullRequest{}, map[int]mergewindow.Readiness{}
	for _, p := range s.PullRequests {
		pulls[p.Number] = p
		got[p.Number] = mergewindow.GitHubAdmission(p, s.BaseSHA, mergewindow.AdmissionProducer{}, mergewindow.BranchRulesAdmission)
	}
	return s.Unread, pulls, got
}

func readinessCensusTestPull(n int) map[string]any {
	pull := windowTestPull(n, "main")
	pull["reviewDecision"], pull["mergeable"] = "REVIEW_REQUIRED", "UNKNOWN"
	pull["baseRef"] = map[string]any{"target": map[string]any{"oid": "base"}}
	return pull
}

// TestGitHubReadinessReadsEachPullRequestAnyConfirmingListNamed: #103 and #104 open while the read
// lists the open pull requests to confirm its full read, one during each of the first two lists, and
// #1 to #3 close before the second page of the last list, so that list moves its later pull requests
// back past its page boundary and names none of #101 to #103. Each pull request an earlier list named
// is still read where the last list does not name it. Where Dispatch holds no open pull request #103,
// as where its event is lost, the read records it, so the window judges #103 among the open pull
// requests: one it does not hold can hold no lower pull request.
//
// Fails where the pull requests to read again are only those the last confirming list named, or where
// a pull request a list named and Dispatch does not hold stays out of the window.
func TestGitHubReadinessReadsEachPullRequestAnyConfirmingListNamed(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{true, false} {
		name := "event_lost"
		if held {
			name = "event_arrived"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			const repo = "acme/widgets"
			r, fake := newReadinessTestReconcile(t)
			if err := r.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			opened := map[int]map[string]any{103: readinessCensusTestPull(103), 104: readinessCensusTestPull(104)}
			fake.mu.Lock()
			fake.pulls = nil
			bases := make([]string, 0, 102)
			for n := 1; n <= 102; n++ {
				fake.pulls = append(fake.pulls, readinessCensusTestPull(n))
				bases = append(bases, "main")
			}
			for n, p := range opened {
				fake.direct[n], fake.rest[n] = p, windowRESTPullAt(n, "the work", "main", fmt.Sprintf("head-%d", n))
			}
			fake.mu.Unlock()
			seedCensusHeads(t, r, repo, bases)
			if held {
				seedWindowHead(t, ctx, r.pool, repo, 103, "main")
			}
			seeded := seedReadinessCoverage(t, r)
			confirmationPages := 0
			fake.readinessQueryTime = func(_, query string) {
				if !strings.Contains(query, "pullRequests(states:OPEN") || strings.Contains(query, "potentialMergeCommit") {
					return
				}
				fake.mu.Lock()
				defer fake.mu.Unlock()
				confirmationPages++
				switch confirmationPages {
				case 2:
					fake.pulls = append(fake.pulls, opened[103])
				case 4:
					fake.pulls = append(fake.pulls, opened[104])
				case 6:
					fake.pulls = fake.pulls[3:]
				}
			}
			if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
				t.Errorf("sweep error = %v; want it incomplete, as membership moved during every confirming read", err)
			}
			fake.mu.Lock()
			pages := confirmationPages
			fake.mu.Unlock()
			if pages != 2*windowReadinessConfirmations {
				t.Fatalf("the read listed %d confirming pages, want %d", pages, 2*windowReadinessConfirmations)
			}
			var heads []string
			if err := r.pool.QueryRow(ctx, `select array_agg(coalesce(github_readiness->>'head', '') order by number)
				from pull_request_window_facts where repo = $1 and number in (101, 102, 103, 104)`, repo).Scan(&heads); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(heads, []string{"head-101", "head-102", "head-103", "head-104"}) {
				t.Errorf("the read recorded the heads %q for #101 to #104; want each read at its head", heads)
			}
			if _, pulls, _ := readinessVerdicts(t, r); pulls[103].Head != "head-103" || pulls[104].Head != "head-104" {
				t.Errorf("the window holds #103 %+v and #104 %+v; want both among the open pull requests at their heads", pulls[103], pulls[104])
			}
			if !readinessCoverageRenewed(t, r, seeded) {
				t.Errorf("the read left the completion clock at %v, want one after %v", readinessCoverage(t, r), seeded)
			}
		})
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

// TestGitHubReadinessKeepsTheErrorOfAConfirmingList: GitHub answers a page of a confirming list
// with 502 on every try, so that list fails and the next one runs. The read returns the 502, and
// its census log line names it. In "fails_then_confirms" the next list confirms the open pull
// requests: #900, ready from an earlier read and named by no list, stays ready, and the completion
// is renewed. In "moves_then_fails" the first list sees a pull request open and the two lists
// after it fail: the completion is renewed and #900 is made unread.
//
// Fails where the read drops the error of a confirming list that failed.
func TestGitHubReadinessKeepsTheErrorOfAConfirmingList(t *testing.T) {
	t.Parallel()
	const canary = "confirming-list-canary"
	for _, tc := range []struct {
		name      string
		fails     func(request int) bool
		confirmed bool
	}{
		{"fails_then_confirms", func(request int) bool { return request <= githubPageAttempts }, true},
		{"moves_then_fails", func(request int) bool { return request > 2 }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			const repo = "acme/widgets"
			r, fake := newReadinessTestReconcileWithClock(t, censusPacingClock{clocktest.New(windowTestStart)})
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base"), readyReadinessPull(900)}
			fake.readinessBranchRules = []any{map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}}}
			seedWindowHead(t, ctx, r.pool, repo, 900, "main")
			primeReadiness(t, r)
			if _, _, got := readinessVerdicts(t, r); !got[900].Ready {
				t.Fatalf("control: before the read #900 is %+v; want it ready", got[900])
			}
			before := seedReadinessCoverage(t, r)
			bases := make([]string, 0, 102)
			fake.mu.Lock()
			fake.pulls = nil
			for n := 1; n <= 102; n++ {
				fake.pulls = append(fake.pulls, readinessCensusTestPull(n))
				bases = append(bases, "main")
			}
			requests := 0
			fake.reply = func(w http.ResponseWriter, _, query string) bool {
				if !strings.Contains(query, "pullRequests(states:OPEN") || strings.Contains(query, "potentialMergeCommit") {
					return false
				}
				requests++
				if !tc.confirmed && requests == 2 {
					opened := readinessCensusTestPull(103)
					fake.pulls = append(fake.pulls, opened)
					fake.direct[103] = opened
					fake.rest[103] = windowRESTPullAt(103, "the work", "main", "head-103")
				}
				if !tc.fails(requests) {
					return false
				}
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"message":"` + canary + `"}`))
				return true
			}
			fake.mu.Unlock()
			seedCensusHeads(t, r, repo, bases)
			err := r.sweepGitHubReadiness(ctx)
			var status *githubapp.StatusError
			if !errors.As(err, &status) || status.Status != http.StatusBadGateway || !strings.Contains(err.Error(), canary) {
				t.Errorf("the read returned %v; want the 502 of the confirming list that failed", err)
			}
			if !readinessCoverageRenewed(t, r, before) {
				t.Fatalf("the read left the completion clock at %v, want one after %v", readinessCoverage(t, r), before)
			}
			if _, _, got := readinessVerdicts(t, r); got[900].Ready != tc.confirmed {
				t.Errorf("#900 is %+v; want it ready only where a confirming list confirmed the open pull requests", got[900])
			}
		})
	}
}

// TestGitHubReadinessBoundLogsAFailedCount: a read's bound counts the open pull requests Dispatch
// holds of the repository. Where that count fails, the read takes the fixed bound and logs why. The
// control counts the open pull requests and logs nothing.
//
// Fails where a failed count leaves no log line.
func TestGitHubReadinessBoundLogsAFailedCount(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const message = "dispatch: merge window readiness read could not count its open pull requests and takes the fixed bound"
	r, _ := newReadinessTestReconcile(t)
	logs := &lockedBuffer{}
	r.logger = slog.New(slog.NewJSONHandler(logs, nil))
	seedCensusHeads(t, r, repo, []string{"main", "main", "main"})
	var open int64
	if err := r.pool.QueryRow(t.Context(), `select count(*) from pull_request_heads where lower(repo) = lower($1) and state = 'open'`,
		repo).Scan(&open); err != nil || open < 3 {
		t.Fatalf("control: %d open pull requests, %v; want at least 3", open, err)
	}
	logged := func() bool {
		return slices.ContainsFunc(loggedRecords(logs), func(record map[string]any) bool { return record["msg"] == message })
	}
	if got, want := r.readinessSweepTimeout(t.Context(), repo), windowReadinessSweepTimeout+time.Duration(open)*windowReadinessSweepPullTime; got != want || logged() {
		t.Fatalf("control: the bound is %v, logged=%t; want %v and no log line", got, logged(), want)
	}
	failed, cancel := context.WithCancel(t.Context())
	cancel()
	if got := r.readinessSweepTimeout(failed, repo); got != windowReadinessSweepTimeout {
		t.Errorf("with a failed count the bound is %v; want %v", got, windowReadinessSweepTimeout)
	}
	if !slices.ContainsFunc(loggedRecords(logs), func(record map[string]any) bool {
		return record["msg"] == message && record["repo"] == repo && record["error"] != nil && record["bound"] != nil
	}) {
		t.Errorf("a failed count logged %q; want %q with the repository, the error and the bound", logs.String(), message)
	}
}

// TestGitHubReadinessStampOutlastsTheBound: another transaction holds the repository row while the
// read stamps its completion. In "bound" the read's bound runs out during that wait: the stamp has
// a limit of its own, waits for the row and renews the completion. In the control "shutdown" the
// read is cancelled for another reason during the wait: the read ends while the row is still held.
// In "bound, then the sweep ends" the bound runs out first, and then the sweep that started the
// read ends, as at shutdown or at the end of a sweep's first reads: the read ends while the row
// is still held.
//
// Fails where the stamp shares the read's bound, so a bound that runs out while the stamp waits for
// a lock loses the completion, or where a stamp past its read's bound ignores the end of its sweep,
// which holds the sweep and its lease for the stamp's whole limit.
func TestGitHubReadinessStampOutlastsTheBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		cause       error
		waits, ends bool
	}{
		{"bound", context.DeadlineExceeded, true, false},
		{"shutdown", context.Canceled, false, false},
		{"bound, then the sweep ends", context.DeadlineExceeded, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			r, fake := newReadinessTestReconcile(t)
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
			fake.readinessBranchRules = []any{map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}}}
			primeReadiness(t, r)
			before := seedReadinessCoverage(t, r)
			repo, err := settingRepo("acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			holder, err := r.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := holder.Exec(ctx, `select from merge_window_repositories where repo = $1 for share`, repo.full); err != nil {
				t.Fatal(err)
			}
			sweep, endSweep := context.WithCancel(ctx)
			defer endSweep()
			read, stop := context.WithCancelCause(sweep)
			defer stop(nil)
			done := make(chan error, 1)
			go func() {
				_, err := r.sweepGitHubReadinessRepository(read, sweep, repo, &windowPassCost{lane: githubapp.GraphQLBulk, queryShare: windowReadinessSweepShare})
				done <- err
			}()
			testwait.Until(t, "the completion stamp waiting for the repository row", func() (any, bool) {
				var waiting bool
				err := r.pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database()
					and wait_event_type = 'Lock' and query like '%where w.repo = $1 for no key update%')`).Scan(&waiting)
				return err, err == nil && waiting
			})
			stop(tc.cause)
			if tc.waits {
				select {
				case err := <-done:
					t.Fatalf("the read ended with %v while its stamp waited for the row; want the stamp to wait", err)
				case <-time.After(time.Second):
				}
			} else {
				testwait.Receive(t, "the end of the cancelled read while the row is held", done)
			}
			if tc.ends {
				endSweep()
				if err := testwait.Receive(t, "the end of the read at the end of its sweep while the row is held", done); !errors.Is(err, context.Canceled) {
					t.Errorf("the read returned %v at the end of its sweep; want its stamp cancelled", err)
				}
				return
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if !tc.waits {
				return
			}
			if err := testwait.Receive(t, "the end of the read", done); err != nil {
				t.Errorf("the read returned %v; want its stamp to succeed", err)
			}
			if !readinessCoverageRenewed(t, r, before) {
				t.Errorf("the completion clock is %v after %v; want it renewed", readinessCoverage(t, r), before)
			}
		})
	}
}

// TestGitHubReadinessSlowRepositoryHoldsNoOther: GitHub holds the first readiness read of
// acme/widgets, the first repository of the sweep, at its merge queue. The first read of
// acme/other, the second repository, on another installation, still ends complete, and it reads
// again once the sweep's interval has passed, while GitHub still holds acme/widgets. That second
// read of acme/other does not end: in "held" GitHub holds it at the merge queue, and in "retrying"
// GitHub answers its merge queue with 504 and the read waits to ask again. GitHub then answers
// acme/widgets: the first read of acme/widgets ends complete, and it does not read again, though
// its interval has passed, because every first read of the sweep has ended. The sweep then ends
// at once, with no error, and cuts short the second read of acme/other, so that read holds no
// later sweep either, and acme/other stays due from its first read. The GitHub client times its
// requests on a clock of its own that stands still, so the move of the sweep's clock adds no
// pacing wait.
//
// Fails where the sweep reads its repositories one after the other, where it reads a repository
// again only in a later sweep, which starts after the slowest read of this one, where a read that
// runs after every first read has ended lets another repository read again, which can keep a
// sweep, and its lease, from ever ending, where the sweep waits for a second read to end, which
// lets a slow second read hold each other repository's next read, or where a second read that the
// sweep cut short while it waited to ask GitHub again counts as a failed read.
func TestGitHubReadinessSlowRepositoryHoldsNoOther(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		retrying bool
	}{{"held", false}, {"retrying", true}} {
		t.Run(tc.name, func(t *testing.T) {
			const slow, fast = "acme/widgets", "acme/other"
			sweepClock := clocktest.New(windowTestStart)
			r, fake := newWindowTestReconcileWithClock(t, &windowTestCI{}, clocktest.New(windowTestStart), slow, fast)
			r.clock = sweepClock
			onInstallationTwo(t, r, fake)
			r.WithGitHubReadiness([]string{slow, fast}, nil)
			r.readinessUnrepaired.Store(true)
			fake.readinessRepos = map[string]bool{slow: true, fast: true}
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
			fake.readinessBranchRules = []any{map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}}}
			primeReadiness(t, r)
			logs := &lockedBuffer{}
			r.logger = slog.New(slog.NewJSONHandler(logs, nil))
			slowHeld, fastHeld := make(chan struct{}, 1), make(chan struct{}, 1)
			slowRelease, fastRelease := make(chan struct{}), make(chan struct{})
			answerSlow, answerFast := sync.OnceFunc(func() { close(slowRelease) }), sync.OnceFunc(func() { close(fastRelease) })
			defer answerSlow()
			defer answerFast()
			var fastQueueReads atomic.Int64
			var gatewayTimeout atomic.Bool
			fake.mu.Lock()
			fake.beforeQueueOf = func(ctx context.Context, repo string) {
				held, release := slowHeld, slowRelease
				if repo == fast {
					if fastQueueReads.Add(1) != 2 {
						return
					}
					if tc.retrying {
						gatewayTimeout.Store(true)
						return
					}
					held, release = fastHeld, fastRelease
				}
				select {
				case held <- struct{}{}:
				default:
				}
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
			fake.reply = func(w http.ResponseWriter, _, query string) bool {
				if !strings.Contains(query, "mergeQueue") || !gatewayTimeout.CompareAndSwap(true, false) {
					return false
				}
				w.WriteHeader(http.StatusGatewayTimeout)
				return true
			}
			fake.mu.Unlock()
			complete := func(repo string) int {
				return len(slices.DeleteFunc(loggedRecords(logs), func(record map[string]any) bool {
					return record["msg"] != "dispatch: merge window readiness census" || record["repo"] != repo || record["complete"] != true
				}))
			}
			done := make(chan error, 1)
			go func() { done <- r.sweepGitHubReadiness(t.Context()) }()
			testwait.Receive(t, "GitHub holding the first read of "+slow, slowHeld)
			testwait.Until(t, "a complete first read of "+fast+" while GitHub holds "+slow, func() (int, bool) {
				n := complete(fast)
				return n, n == 1
			})
			row := readinessCensusRow(t, r, fast)
			next := windowTestStart.Add(windowReadinessSweepInterval)
			sweepClock.AwaitArmedAt(t, "the next read of "+fast, next)
			sweepClock.Set(next)
			if tc.retrying {
				sweepClock.AwaitArmedAt(t, "the second read of "+fast+" waiting to ask GitHub again after its 504", next.Add(time.Second))
			} else {
				testwait.Receive(t, "GitHub holding the second read of "+fast+" one interval later", fastHeld)
			}
			if n := complete(slow); n != 0 {
				t.Fatalf("%d complete reads of %s while GitHub held it; want none", n, slow)
			}
			answerSlow()
			if err := testwait.Receive(t, "the end of the sweep while the second read of "+fast+" has not ended", done); err != nil {
				t.Errorf("the sweep returned %v; want no error, as each first read was complete", err)
			}
			if got, want := []int{complete(slow), complete(fast)}, []int{1, 1}; !slices.Equal(got, want) {
				t.Errorf("complete reads of %s and %s: %v; want %v", slow, fast, got, want)
			}
			if at, _ := r.readinessCensusStart(fast); !at.Equal(windowTestStart) || readinessCensusRow(t, r, fast) != row {
				t.Errorf("%s holds the census start %v and the row %s after the sweep cut its second read short; want %v and %s, as after its first read", fast, at, readinessCensusRow(t, r, fast), windowTestStart, row)
			}
		})
	}
}

// TestGitHubReadinessSweepEndCutsShortAStampPastItsBound: acme/widgets and acme/other both owe a
// census. Another transaction holds the repository row of acme/widgets, so its first read waits
// at the claim of its pushes, before its bound begins. The first read of acme/other ends complete,
// and a second transaction then holds its repository row. Its second read, one interval later,
// gets GitHub's answer ten seconds before its bound and comes to its completion stamp, which waits
// for the row; the read's bound runs out while the stamp waits, as the stamp has a limit of its
// own, thirty seconds from its start. The first transaction then lets acme/widgets
// go: its first read ends complete. The census pass ends at once, with no error, and cuts the
// stamp short while the row is still held: the census of that second read names the cancel, not
// the database's statement timeout. acme/other stays owed as after its first read. The GitHub
// client times its requests on a clock of its own that stands still.
//
// Fails where a stamp past its read's bound ignores the end of its pass, which holds the pass,
// and each other repository's next read, for the rest of the stamp's limit.
func TestGitHubReadinessSweepEndCutsShortAStampPastItsBound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const slow, fast = "acme/widgets", "acme/other"
	const stampCutTimeout = store.RoleStatementTimeout / 3
	sweepClock := clocktest.New(windowTestStart)
	r, fake := newWindowTestReconcileWithClock(t, &windowTestCI{}, clocktest.New(windowTestStart), slow, fast)
	r.clock = sweepClock
	onInstallationTwo(t, r, fake)
	r.WithGitHubReadiness([]string{slow, fast}, nil)
	r.readinessUnrepaired.Store(true)
	fake.readinessRepos = map[string]bool{slow: true, fast: true}
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}}}
	primeReadiness(t, r)
	start := windowTestStart.Add(windowReadinessSweepInterval)
	sweepClock.Set(start)
	backdateReadinessCensus(t, r, slow, windowReadinessSweepInterval)
	backdateReadinessCensus(t, r, fast, windowReadinessSweepInterval)
	repeat := start.Add(windowReadinessSweepInterval)
	bound := repeat.Add(r.readinessSweepTimeout(ctx, fast))
	logs := &lockedBuffer{}
	r.logger = slog.New(slog.NewJSONHandler(logs, nil))
	slowPID, releaseSlow := holdReadinessRow(t, r, slow)
	defer releaseSlow()
	fastHeld, fastRelease := make(chan struct{}, 1), make(chan struct{})
	answerFast := sync.OnceFunc(func() { close(fastRelease) })
	defer answerFast()
	var fastQueueReads atomic.Int64
	fake.mu.Lock()
	fake.beforeQueueOf = func(ctx context.Context, repo string) {
		if repo != fast || fastQueueReads.Add(1) != 2 {
			return
		}
		select {
		case fastHeld <- struct{}{}:
		default:
		}
		select {
		case <-fastRelease:
		case <-ctx.Done():
		}
	}
	fake.mu.Unlock()
	complete := func(repo string) int {
		return len(slices.DeleteFunc(loggedRecords(logs), func(record map[string]any) bool {
			return record["msg"] != "dispatch: merge window readiness census" || record["repo"] != repo || record["complete"] != true
		}))
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.readOwedGitHubReadiness(ctx)
		done <- err
	}()
	testwait.Until(t, "the first read of "+slow+" waiting for its row", readinessWaitsFor(t, r, slowPID, "set github_readiness_census_push_at"))
	testwait.Until(t, "a complete first read of "+fast, func() (int, bool) {
		n := complete(fast)
		return n, n == 1
	})
	row := readinessCensusRow(t, r, fast)
	sweepClock.AwaitArmedAt(t, "the second read of "+fast, repeat)
	sweepClock.Set(repeat)
	testwait.Receive(t, "GitHub holding the second read of "+fast, fastHeld)
	fastPID, releaseFast := holdReadinessRow(t, r, fast)
	defer releaseFast()
	sweepClock.Set(bound.Add(-10 * time.Second))
	answerFast()
	testwait.Until(t, "the stamp of the second read of "+fast+" waiting for its row", readinessWaitsFor(t, r, fastPID, "where w.repo = $1 for no key update"))
	sweepClock.Set(bound)
	releaseSlow()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the pass returned %v; want no error, as each first read was complete", err)
		}
	case <-time.After(stampCutTimeout):
		t.Fatalf("the pass did not end within %s of the end of its first reads while the stamp of %s waited for its row; want it to cut the stamp short, well before the database's own statement timeout", stampCutTimeout, fast)
	}
	if got, want := []int{complete(slow), complete(fast)}, []int{1, 1}; !slices.Equal(got, want) {
		t.Errorf("complete reads of %s and %s: %v; want %v", slow, fast, got, want)
	}
	cut := slices.DeleteFunc(loggedRecords(logs), func(record map[string]any) bool {
		return record["msg"] != "dispatch: merge window readiness census" || record["repo"] != fast || record["complete"] != false
	})
	if len(cut) != 1 || !strings.Contains(fmt.Sprint(cut[0]["error"]), context.Canceled.Error()) {
		t.Errorf("the census of the second read of %s: %v; want one read that the end of the pass cancelled", fast, cut)
	}
	releaseFast()
	if at, _ := r.readinessCensusStart(fast); !at.Equal(start) || readinessCensusRow(t, r, fast) != row {
		t.Errorf("%s holds the census start %v and the row %s after the pass cut its second read short; want %v and %s, as after its first read", fast, at, readinessCensusRow(t, r, fast), start, row)
	}
}

// TestGitHubReadinessCutSecondReadStillWakesTheRepairItOwes: GitHub holds the first read of
// acme/widgets at its merge queue, and acme/other reads again one interval later. In that second
// read GitHub answers #7 UNKNOWN, so #7 owes the readiness repair another read, and then holds the
// next review page of #8, in the same batch as #7. In "cut", GitHub then answers acme/widgets: its
// first read ends, and the sweep's end cuts the second read of acme/other. In the control, GitHub
// answers the review page and the second read ends by itself. In both, the repair has a wake since
// the second read began. The reviewer of INFRA-9374 wrote the scenario (review 6587798210 on #22076).
//
// Fails where the wake of the repair goes out after the batch, on the read's context: a cut between
// #7's write and that wake leaves #7 owed with no wake, and the repair, which holds no timer for a
// read it was not woken for, waits for another wake or the next sweep.
func TestGitHubReadinessCutSecondReadStillWakesTheRepairItOwes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cut  bool
	}{{"control, the second read ends by itself", false}, {"cut", true}} {
		t.Run(tc.name, func(t *testing.T) {
			const slow, fast = "acme/widgets", "acme/other"
			ctx := t.Context()
			sweepClock := clocktest.New(windowTestStart)
			r, fake := newWindowTestReconcileWithClock(t, &windowTestCI{}, clocktest.New(windowTestStart), slow, fast)
			r.clock = sweepClock
			onInstallationTwo(t, r, fake)
			seedWindowHead(t, ctx, r.pool, slow, 8, "main")
			seedWindowHead(t, ctx, r.pool, fast, 8, "main")
			r.WithGitHubReadiness([]string{slow, fast}, nil)
			r.readinessUnrepaired.Store(true)
			good := []map[string]any{readinessTestPullAt(7, "head-7", "MERGEABLE"), readinessTestPullAt(8, "head-8", "MERGEABLE")}
			paged := readinessTestPullAt(8, "head-8", "MERGEABLE")
			paged["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": true, "endCursor": "page-1"}, "nodes": []any{}}
			unknown := []map[string]any{readinessTestPullAt(7, "head-7", "UNKNOWN"), paged}
			fake.readinessRepos = map[string]bool{slow: true, fast: true}
			fake.pulls = good
			fake.reviewPageHead = "head-8"
			fake.nextReviews = map[int][]any{8: {}}
			fake.readinessBranchRules = []any{map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}}}
			primeReadiness(t, r)
			slowHeld, slowRelease := make(chan struct{}, 1), make(chan struct{})
			reviewHeld, reviewRelease := make(chan struct{}, 1), make(chan struct{})
			answerSlow, answerReview := sync.OnceFunc(func() { close(slowRelease) }), sync.OnceFunc(func() { close(reviewRelease) })
			defer answerSlow()
			defer answerReview()
			fake.mu.Lock()
			fake.beforeQueueOf = func(ctx context.Context, repo string) {
				if repo == fast {
					return
				}
				select {
				case slowHeld <- struct{}{}:
				default:
				}
				select {
				case <-slowRelease:
				case <-ctx.Done():
				}
			}
			fake.beforeReviews = func() {
				select {
				case reviewHeld <- struct{}{}:
				default:
				}
				<-reviewRelease
			}
			fake.mu.Unlock()
			wakes := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
			done := make(chan error, 1)
			go func() { done <- r.sweepGitHubReadiness(ctx) }()
			testwait.Receive(t, "GitHub holding the first read of "+slow, slowHeld)
			next := windowTestStart.Add(windowReadinessSweepInterval)
			sweepClock.AwaitArmedAt(t, "the second read of "+fast, next)
			row := readinessCensusRow(t, r, fast)
			notificationsBeforeMarker(t, ctx, r.pool, wakes, MergeWindowRefreshChannel)
			fake.mu.Lock()
			fake.pulls = unknown
			fake.mu.Unlock()
			sweepClock.Set(next)
			testwait.Receive(t, "GitHub holding the review page of #8 in the second read of "+fast, reviewHeld)
			if !readinessRetryOwed(t, r, fast, 7) {
				t.Fatalf("control: #7 of %s owes the repair no read after GitHub answered it UNKNOWN", fast)
			}
			fake.mu.Lock()
			fake.pulls = good
			fake.mu.Unlock()
			if tc.cut {
				answerSlow()
				if err := testwait.Receive(t, "the end of the sweep", done); err != nil {
					t.Fatalf("the sweep returned %v; want no error, as each first read was complete", err)
				}
				if at, _ := r.readinessCensusStart(fast); !at.Equal(windowTestStart) || readinessCensusRow(t, r, fast) != row {
					t.Fatalf("control: %s holds the census start %v and the row %s; want %v and %s, as the sweep's end cut its second read", fast, at, readinessCensusRow(t, r, fast), windowTestStart, row)
				}
			} else {
				answerReview()
				sweepClock.AwaitArmedAt(t, "the third read of "+fast+" once its second read has ended", next.Add(windowReadinessSweepInterval))
			}
			if readinessRetryOwed(t, r, fast, 7) && notifiedBeforeMarker(t, ctx, r.pool, wakes, MergeWindowRefreshChannel) == nil {
				t.Errorf("#7 of %s owes the repair a read, and the repair had no wake since the second read began", fast)
			}
			if !tc.cut {
				answerSlow()
				testwait.Receive(t, "the end of the sweep", done)
			}
		})
	}
}

func readinessTestPullAt(number int, head, mergeable string) map[string]any {
	p := readinessTestPull(mergeable, "base")
	p["number"], p["headRefOid"], p["headRefName"] = number, head, "branch-"+head
	p["potentialMergeCommit"] = map[string]any{"oid": "test-merge-" + head, "statusCheckRollup": nil,
		"parents": map[string]any{"nodes": []any{map[string]any{"oid": "base"}, map[string]any{"oid": head}}}}
	return p
}

func readinessRetryOwed(t *testing.T, r *WindowReconcile, repo string, number int) bool {
	t.Helper()
	var owed bool
	if err := r.pool.QueryRow(t.Context(), `select coalesce(github_readiness_fence->>'retry' = 'true', false)
		from pull_request_window_facts where repo = $1 and number = $2`, repo, number).Scan(&owed); err != nil {
		t.Fatalf("read the repair's retry of #%d of %s: %v", number, repo, err)
	}
	return owed
}

// TestGitHubReadinessScheduleReadsEachRepositoryAtItsOwnTime: with no repair, each repository owes
// a census five minutes after its last one. acme/widgets last listed five minutes before the
// schedule starts, and acme/other three minutes before. The schedule's first pass reads
// acme/widgets at once, and acme/other at its own due time two minutes later, not at once with
// acme/widgets. The pass after that is five minutes after the read of acme/widgets began. The
// database's clock, which the due times also read, does not move with the test's clock, so before
// the test moves its clock two minutes it moves each repository's last census back as far and a
// little more.
//
// Fails where a pass of the schedule reads every repository at its start: a repository whose
// last read began at another time then reads early.
func TestGitHubReadinessScheduleReadsEachRepositoryAtItsOwnTime(t *testing.T) {
	t.Parallel()
	const early, late = "acme/widgets", "acme/other"
	r, fake := newWindowTestReconcileWithClock(t, &windowTestCI{}, clocktest.New(windowTestStart), early, late)
	onInstallationTwo(t, r, fake)
	fake.readinessRepos = map[string]bool{early: true, late: true}
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}}}
	r.WithGitHubReadiness([]string{early, late}, nil)
	r.readinessUnrepaired.Store(true)
	primeReadiness(t, r)
	forgetReadinessCensusStarts(r)
	backdateReadinessCensus(t, r, early, windowReadinessSweepInterval)
	backdateReadinessCensus(t, r, late, windowReadinessSweepInterval-2*time.Minute)
	logs := &lockedBuffer{}
	r.logger = slog.New(slog.NewJSONHandler(logs, nil))
	complete := func(repo string) int {
		return len(slices.DeleteFunc(loggedRecords(logs), func(record map[string]any) bool {
			return record["msg"] != "dispatch: merge window readiness census" || record["repo"] != repo || record["complete"] != true
		}))
	}
	clock := startReadinessLoop(t, r, windowReadinessSweepLease, func(ctx context.Context, leases duty.Leases) {
		go r.runGitHubReadinessSweep(ctx, leases, nil)
	})
	testwait.Until(t, "a complete read of "+early+" in the first pass", func() (int, bool) {
		n := complete(early)
		return n, n == 1
	})
	lateDue := windowTestStart.Add(2 * time.Minute)
	near := func(at time.Time) bool { return !at.After(lateDue) && at.After(lateDue.Add(-5*time.Second)) }
	armed := testwait.Until(t, "the read of "+late+" waiting for its own time", func() ([]time.Time, bool) {
		armed := clock.Armed()
		return armed, slices.ContainsFunc(armed, near)
	})
	if n := complete(late); n != 0 {
		t.Fatalf("the first pass read %s %d times at %v; want it to wait for about %v", late, n, windowTestStart, lateDue)
	}
	backdateReadinessCensus(t, r, early, 2*time.Minute+10*time.Second)
	backdateReadinessCensus(t, r, late, 2*time.Minute+10*time.Second)
	clock.Set(armed[slices.IndexFunc(armed, near)])
	testwait.Until(t, "a complete read of "+late+" at its own time", func() (int, bool) {
		n := complete(late)
		return n, n == 1
	})
	clock.AwaitArmedAt(t, "the next pass five minutes after the read of "+early+" began", windowTestStart.Add(windowReadinessSweepInterval))
}

// TestGitHubReadinessAFirstReadThatStartsDuringAPassIsNotCutShort: acme/widgets owes a census at
// once and acme/other one minute later. GitHub holds the read of acme/widgets. At its due time
// acme/other starts its first read of the pass; GitHub holds it too, and another transaction then
// holds its repository row, so once GitHub answers, its completion stamp waits for the row after
// its listing. GitHub then answers acme/widgets, whose read ends complete. The pass does not end
// and does not cut the read of acme/other short: once the row is free, that read ends complete,
// the pass ends with no error, and acme/other holds the census start of that read, so the next
// pass does not list it again for five minutes. acme/other asks GitHub for its queue once.
//
// Fails where a read that starts while the pass runs can be cut short when the reads due at the
// pass's start end, which throws away the requests it sent and leaves the repository owed, so the
// next pass lists it again at once.
func TestGitHubReadinessAFirstReadThatStartsDuringAPassIsNotCutShort(t *testing.T) {
	t.Parallel()
	const held, later = "acme/widgets", "acme/other"
	sweepClock := clocktest.New(windowTestStart)
	r, fake := newWindowTestReconcileWithClock(t, &windowTestCI{}, clocktest.New(windowTestStart), held, later)
	r.clock = sweepClock
	onInstallationTwo(t, r, fake)
	r.WithGitHubReadiness([]string{held, later}, nil)
	r.readinessUnrepaired.Store(true)
	fake.readinessRepos = map[string]bool{held: true, later: true}
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}}}
	primeReadiness(t, r)
	forgetReadinessCensusStarts(r)
	backdateReadinessCensus(t, r, held, windowReadinessSweepInterval)
	backdateReadinessCensus(t, r, later, windowReadinessSweepInterval-time.Minute)
	logs := &lockedBuffer{}
	r.logger = slog.New(slog.NewJSONHandler(logs, nil))
	heldRead, laterRead := make(chan struct{}, 1), make(chan struct{}, 1)
	heldRelease, laterRelease := make(chan struct{}), make(chan struct{})
	answerHeld, answerLater := sync.OnceFunc(func() { close(heldRelease) }), sync.OnceFunc(func() { close(laterRelease) })
	defer answerHeld()
	defer answerLater()
	var laterQueueReads atomic.Int64
	fake.mu.Lock()
	fake.beforeQueueOf = func(ctx context.Context, repo string) {
		at, release := heldRead, heldRelease
		if repo == later {
			laterQueueReads.Add(1)
			at, release = laterRead, laterRelease
		}
		select {
		case at <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	fake.mu.Unlock()
	complete := func(repo string) int {
		return len(slices.DeleteFunc(loggedRecords(logs), func(record map[string]any) bool {
			return record["msg"] != "dispatch: merge window readiness census" || record["repo"] != repo || record["complete"] != true
		}))
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.readOwedGitHubReadiness(t.Context())
		done <- err
	}()
	testwait.Receive(t, "GitHub holding the read of "+held, heldRead)
	laterDue := windowTestStart.Add(time.Minute)
	near := func(at time.Time) bool { return !at.After(laterDue) && at.After(laterDue.Add(-5*time.Second)) }
	armed := testwait.Until(t, "the read of "+later+" waiting for its due time", func() ([]time.Time, bool) {
		armed := sweepClock.Armed()
		return armed, slices.ContainsFunc(armed, near)
	})
	laterStart := armed[slices.IndexFunc(armed, near)]
	sweepClock.Set(laterStart)
	testwait.Receive(t, "GitHub holding the read of "+later+" that started during the pass", laterRead)
	holder, releaseRow := holdReadinessRow(t, r, later)
	defer releaseRow()
	answerLater()
	testwait.Until(t, "the stamp of the read of "+later+" waiting for its row", readinessWaitsFor(t, r, holder, "where w.repo = $1 for no key update"))
	answerHeld()
	testwait.Until(t, "a complete read of "+held, func() (int, bool) {
		n := complete(held)
		return n, n == 1
	})
	testwait.Quiet(t, "the end of the pass", done, time.Second,
		"no state shows that the pass will not end: where it cuts the read short it ends within milliseconds of the complete read of "+held)
	releaseRow()
	if err := testwait.Receive(t, "the end of the pass once the row is free", done); err != nil {
		t.Errorf("the pass returned %v; want no error, as each read was complete", err)
	}
	if n := complete(later); n != 1 {
		t.Errorf("%d complete reads of %s; want the one that started during the pass", n, later)
	}
	if at, ok := r.readinessCensusStart(later); !ok || !at.Equal(laterStart) {
		t.Errorf("%s holds the census start %v (%t); want %v, the start of its read during the pass", later, at, ok, laterStart)
	}
	if n := laterQueueReads.Load(); n != 1 {
		t.Errorf("%s asked GitHub for its queue %d times; want once", later, n)
	}
}

// forgetReadinessCensusStarts drops the censuses this process recorded, so each repository's due
// time comes from its repository row alone.
func forgetReadinessCensusStarts(r *WindowReconcile) {
	r.readinessCensusMu.Lock()
	defer r.readinessCensusMu.Unlock()
	r.readinessCensusAt, r.readinessCensusEnd = nil, nil
}

// backdateReadinessCensus moves the last census attempt of repo back by age on the database's
// clock, which the test's clocks do not move.
func backdateReadinessCensus(t *testing.T, r *WindowReconcile, repo string, age time.Duration) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `update merge_window_repositories
		set github_readiness_complete_at = github_readiness_complete_at - $2::interval,
			github_readiness_empty_at = github_readiness_empty_at - $2::interval
		where repo = $1`, repo, age); err != nil {
		t.Fatal(err)
	}
}

// holdReadinessRow holds repo's repository row in a share lock until the returned release, and
// answers the backend of the holder.
func holdReadinessRow(t *testing.T, r *WindowReconcile, repo string) (int32, func()) {
	t.Helper()
	ctx := t.Context()
	holder, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { _ = holder.Rollback(context.WithoutCancel(ctx)) })
	var pid int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		release()
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `select from merge_window_repositories where repo = $1 for share`, repo); err != nil {
		release()
		t.Fatal(err)
	}
	return pid, release
}

// readinessWaitsFor answers whether a statement that holds statement waits for a lock of holder.
func readinessWaitsFor(t *testing.T, r *WindowReconcile, holder int32, statement string) func() (any, bool) {
	return func() (any, bool) {
		var waiting bool
		err := r.pool.QueryRow(t.Context(), `select exists (select from pg_stat_activity where datname = current_database()
			and wait_event_type = 'Lock' and strpos(query, $2) > 0 and $1::int = any(pg_blocking_pids(pid)))`, holder, statement).Scan(&waiting)
		return err, err == nil && waiting
	}
}

// readinessCensusRow answers the census columns of repo's repository row: its last complete
// census, its retry and its failures.
func readinessCensusRow(t *testing.T, r *WindowReconcile, repo string) string {
	t.Helper()
	var row string
	if err := r.pool.QueryRow(t.Context(), `select concat_ws(' ', github_readiness_complete_at, github_readiness_retry_at,
		github_readiness_census_failures) from merge_window_repositories where repo = $1`, repo).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}

// TestGitHubReadinessCountEndsAtItsOwnLimit: another transaction holds a table that a count of the
// readiness read needs. In "bound" that is the count of the open pull requests for the read's
// bound (readinessSweepTimeout), and in "coverage" the check at start that every repository holds
// coverage (readinessCovered). While the count waits for the table, its own limit
// (windowReadinessCountTimeout) is armed on the read's clock. Once that clock passes the limit,
// the count ends: the bound takes the fixed bound and logs why, with the deadline as the error,
// and the check answers that coverage is not held.
//
// Fails where a count has no limit of its own, which leaves it to wait for as long as the
// connection pool or the database lets it.
func TestGitHubReadinessCountEndsAtItsOwnLimit(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	const message = "dispatch: merge window readiness read could not count its open pull requests and takes the fixed bound"
	for _, tc := range []struct {
		name, table, statement string
		count                  func(context.Context, *WindowReconcile) any
		want                   any
	}{
		{"bound", "pull_request_heads", "select count(*) from pull_request_heads where lower(repo) = lower($1)",
			func(ctx context.Context, r *WindowReconcile) any { return r.readinessSweepTimeout(ctx, repo) }, windowReadinessSweepTimeout},
		{"coverage", "merge_window_repositories", "left join merge_window_repositories w on w.repo = c.repo",
			func(ctx context.Context, r *WindowReconcile) any { return r.readinessCovered(ctx) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			fakeClock := clocktest.New(windowTestStart)
			r, fake := newReadinessTestReconcileWithClock(t, fakeClock)
			fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
			primeReadiness(t, r)
			logs := &lockedBuffer{}
			r.logger = slog.New(slog.NewJSONHandler(logs, nil))
			holder, err := r.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
			var holderPID int32
			if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
				t.Fatal(err)
			}
			if _, err := holder.Exec(ctx, `lock table `+tc.table+` in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			done := make(chan any, 1)
			go func() { done <- tc.count(ctx, r) }()
			testwait.Until(t, "the count waiting for "+tc.table+" that the holder locked", func() (any, bool) {
				var waiting bool
				err := r.pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database()
					and wait_event_type = 'Lock' and strpos(query, $1) > 0 and $2::int = any(pg_blocking_pids(pid)))`,
					tc.statement, holderPID).Scan(&waiting)
				return err, err == nil && waiting
			})
			limit := windowTestStart.Add(windowReadinessCountTimeout)
			if !slices.ContainsFunc(fakeClock.Armed(), limit.Equal) {
				t.Fatalf("the count waits for %s with the timers %v armed; want its own limit armed for %v", tc.table, fakeClock.Armed(), limit)
			}
			select {
			case got := <-done:
				t.Fatalf("the count answered %v before its limit passed; want it to wait for %s", got, tc.table)
			default:
			}
			fakeClock.Set(limit)
			if got := testwait.Receive(t, "the end of the count at its limit", done); got != tc.want {
				t.Errorf("the count answered %v; want %v", got, tc.want)
			}
			if tc.name == "bound" && !slices.ContainsFunc(loggedRecords(logs), func(record map[string]any) bool {
				failure, _ := record["error"].(string)
				return record["msg"] == message && record["repo"] == repo && strings.Contains(failure, context.DeadlineExceeded.Error())
			}) {
				t.Errorf("the count that ended at its limit logged %q; want %q with the repository and the deadline as the error", logs.String(), message)
			}
		})
	}
}
