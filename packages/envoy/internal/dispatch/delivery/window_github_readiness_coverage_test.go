package delivery

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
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
