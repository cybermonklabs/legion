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
	for _, p := range gitAsGitHub(s).PullRequests {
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
				done <- r.sweepGitHubReadinessRepository(read, sweep, repo, &windowPassCost{lane: githubapp.GraphQLBulk, queryShare: windowReadinessSweepShare})
			}()
			testwait.Until(t, "the completion stamp waiting for the repository row", func() (any, bool) {
				var waiting bool
				err := r.pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database()
					and wait_event_type = 'Lock' and query like '%set github_readiness_complete_at = $2%')`).Scan(&waiting)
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
			r.WithGitHubReadiness([]string{slow, fast})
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
			if due := r.readinessDue(fast); !due.Equal(next) {
				t.Errorf("%s is due at %v after the sweep cut its second read short; want %v, five minutes after its first read began", fast, due, next)
			}
		})
	}
}

// TestGitHubReadinessSweepEndCutsShortAStampPastItsBound: the first read of acme/other ends complete
// while acme/widgets waits for its own due time, and another transaction then holds the repository
// row of acme/other. Its second read, one interval later, comes to its completion stamp, which waits
// for the row, and the read's bound runs out while the stamp waits, as the stamp has a limit of its
// own. The first read of acme/widgets then ends complete. The sweep ends at once, with no error, and
// cuts the stamp short while the row is still held: the census of that second read names the
// cancel, not the database's statement timeout. acme/other stays due from its first read. The
// GitHub client times its requests on a clock of its own that stands still.
//
// Fails where a stamp past its read's bound ignores the end of its sweep, which holds the sweep,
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
	r.WithGitHubReadiness([]string{slow, fast})
	fake.readinessRepos = map[string]bool{slow: true, fast: true}
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}}}
	primeReadiness(t, r)
	start := windowTestStart.Add(windowReadinessSweepInterval)
	sweepClock.Set(start)
	repeat := start.Add(windowReadinessSweepInterval)
	bound := repeat.Add(r.readinessSweepTimeout(ctx, fast))
	slowDue := bound.Add(-20 * time.Second)
	r.setReadinessDue(slow, slowDue)
	logs := &lockedBuffer{}
	r.logger = slog.New(slog.NewJSONHandler(logs, nil))
	slowHeld, fastHeld := make(chan struct{}, 1), make(chan struct{}, 1)
	slowRelease, fastRelease := make(chan struct{}), make(chan struct{})
	answerSlow, answerFast := sync.OnceFunc(func() { close(slowRelease) }), sync.OnceFunc(func() { close(fastRelease) })
	defer answerSlow()
	defer answerFast()
	var fastQueueReads atomic.Int64
	fake.mu.Lock()
	fake.beforeQueueOf = func(ctx context.Context, repo string) {
		held, release := slowHeld, slowRelease
		if repo == fast {
			if fastQueueReads.Add(1) != 2 {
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
	fake.mu.Unlock()
	complete := func(repo string) int {
		return len(slices.DeleteFunc(loggedRecords(logs), func(record map[string]any) bool {
			return record["msg"] != "dispatch: merge window readiness census" || record["repo"] != repo || record["complete"] != true
		}))
	}
	done := make(chan error, 1)
	go func() { done <- r.readGitHubReadinessRepositories(ctx, true) }()
	testwait.Until(t, "a complete first read of "+fast, func() (int, bool) {
		n := complete(fast)
		return n, n == 1
	})
	holder, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	var holderPID int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `select from merge_window_repositories where repo = $1 for share`, fast); err != nil {
		t.Fatal(err)
	}
	sweepClock.AwaitArmedAt(t, "the second read of "+fast, repeat)
	sweepClock.Set(repeat)
	testwait.Receive(t, "GitHub holding the second read of "+fast, fastHeld)
	sweepClock.AwaitArmedAt(t, "the first read of "+slow+" at its due time", slowDue)
	sweepClock.Set(slowDue)
	testwait.Receive(t, "GitHub holding the first read of "+slow, slowHeld)
	answerFast()
	stamping := func() (any, bool) {
		var waiting bool
		err := r.pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database()
			and wait_event_type = 'Lock' and strpos(query, 'set github_readiness_complete_at = $2') > 0
			and $1::int = any(pg_blocking_pids(pid)))`, holderPID).Scan(&waiting)
		return err, err == nil && waiting
	}
	testwait.Until(t, "the stamp of the second read of "+fast+" waiting for its row", stamping)
	sweepClock.Set(bound)
	answerSlow()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("the sweep returned %v; want no error, as each first read was complete", err)
		}
	case <-time.After(stampCutTimeout):
		t.Fatalf("the sweep did not end within %s of the end of its first reads while the stamp of %s waited for its row; want it to cut the stamp short, well before the database's own statement timeout", stampCutTimeout, fast)
	}
	if got, want := []int{complete(slow), complete(fast)}, []int{1, 1}; !slices.Equal(got, want) {
		t.Errorf("complete reads of %s and %s: %v; want %v", slow, fast, got, want)
	}
	cut := slices.DeleteFunc(loggedRecords(logs), func(record map[string]any) bool {
		return record["msg"] != "dispatch: merge window readiness census" || record["repo"] != fast || record["complete"] != false
	})
	if len(cut) != 1 || !strings.Contains(fmt.Sprint(cut[0]["error"]), context.Canceled.Error()) {
		t.Errorf("the census of the second read of %s: %v; want one read that the end of the sweep cancelled", fast, cut)
	}
	if due := r.readinessDue(fast); !due.Equal(repeat) {
		t.Errorf("%s is due at %v after the sweep cut its second read short; want %v, five minutes after its first read began", fast, due, repeat)
	}
}

// TestGitHubReadinessCutSecondReadStillWakesTheRepairItOwes: GitHub holds the first read of
// acme/widgets at its merge queue, and acme/other reads again one interval later. In that second
// read GitHub answers #7 UNKNOWN, so #7 owes the readiness repair another read, and then holds the
// second check page of #8, in the same batch as #7. In "cut", GitHub then answers acme/widgets: its
// first read ends, and the sweep's end cuts the second read of acme/other. In the control, GitHub
// answers the check page and the second read ends by itself. In both, the repair has a wake since
// the second read began. The reviewer of INFRA-9374 wrote the scenario (review 6587798210 on #22076).
// #7 is a Legion task's pull request, as only a Legion task's UNKNOWN owes the repair a read.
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
			seedLinkIssues(t, ctx, r.pool, 1)
			if err := ConfigureTaskReadinessRepositories(ctx, r.pool, []string{fast}); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `
				insert into workflow_task_slots (issue_key, task_key, task_id) values ('LINK-1', 'default/work', 'work');
				insert into workflow_task_pull_requests (repo, number, issue_key, task_key)
				values ('acme/other', 7, 'LINK-1', 'default/work')`); err != nil {
				t.Fatal(err)
			}
			r.WithGitHubReadiness([]string{slow, fast})
			good := []map[string]any{readinessTestPullAt(7, "head-7", "MERGEABLE"), readinessTestPullAt(8, "head-8", "MERGEABLE")}
			paged := readinessTestPullAt(8, "head-8", "MERGEABLE")
			checkPage := func(end int) map[string]any {
				return map[string]any{"commit": map[string]any{"oid": "head-8"}, "contexts": map[string]any{"totalCount": 2,
					"pageInfo": map[string]any{"hasNextPage": end < 2, "endCursor": fmt.Sprint(end)},
					"nodes": []any{map[string]any{"id": fmt.Sprint("8:", end), "__typename": "CheckRun", "databaseId": 800 + end,
						"name": "optional", "status": "COMPLETED", "conclusion": "SUCCESS"}}}}
			}
			paged["statusCheckRollup"] = checkPage(1)
			unknown := []map[string]any{readinessTestPullAt(7, "head-7", "UNKNOWN"), paged}
			fake.readinessRepos = map[string]bool{slow: true, fast: true}
			fake.pulls = good
			fake.readinessPages = map[string]map[string]any{"head-8:1": checkPage(2)}
			fake.readinessBranchRules = []any{map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}}}
			primeReadiness(t, r)
			slowHeld, slowRelease := make(chan struct{}, 1), make(chan struct{})
			pageHeld, pageRelease := make(chan struct{}, 1), make(chan struct{})
			answerSlow, answerPage := sync.OnceFunc(func() { close(slowRelease) }), sync.OnceFunc(func() { close(pageRelease) })
			defer answerSlow()
			defer answerPage()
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
			fake.readinessQueryTime = func(repo, query string) {
				if repo != fast || !strings.Contains(query, "object(oid:$oid)") {
					return
				}
				select {
				case pageHeld <- struct{}{}:
				default:
				}
				<-pageRelease
			}
			fake.mu.Unlock()
			wakes := listenConn(t, ctx, r.pool, MergeWindowRefreshChannel)
			done := make(chan error, 1)
			go func() { done <- r.sweepGitHubReadiness(ctx) }()
			testwait.Receive(t, "GitHub holding the first read of "+slow, slowHeld)
			next := windowTestStart.Add(windowReadinessSweepInterval)
			sweepClock.AwaitArmedAt(t, "the second read of "+fast, next)
			notificationsBeforeMarker(t, ctx, r.pool, wakes, MergeWindowRefreshChannel)
			fake.mu.Lock()
			fake.pulls = unknown
			fake.mu.Unlock()
			sweepClock.Set(next)
			testwait.Receive(t, "GitHub holding the second check page of #8 in the second read of "+fast, pageHeld)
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
				if due := r.readinessDue(fast); !due.Equal(next) {
					t.Fatalf("control: %s is due at %v; want %v, as the sweep's end cut its second read", fast, due, next)
				}
			} else {
				answerPage()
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

// TestGitHubReadinessScheduleReadsEachRepositoryAtItsOwnTime: acme/widgets was last read at the
// start of the test's clock, and acme/other two minutes later. The schedule's first sweep, five
// minutes after the start, reads acme/widgets at once, and acme/other in the same sweep once five
// minutes have passed since its own last read began. The schedule's next sweep is five minutes
// after the read of acme/widgets began.
//
// Fails where a sweep of the schedule reads every repository at its start: a repository whose
// last read began at another time, as a repository does that read again while a slow one still
// read, then reads early, or waits for a whole interval after a sweep that a slow one held.
func TestGitHubReadinessScheduleReadsEachRepositoryAtItsOwnTime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const early, late = "acme/widgets", "acme/other"
	r, fake := newWindowTestReconcileWithClock(t, &windowTestCI{}, clocktest.New(windowTestStart), early, late)
	onInstallationTwo(t, r, fake)
	fake.readinessRepos = map[string]bool{early: true, late: true}
	fake.pulls = []map[string]any{readinessTestPull("MERGEABLE", "base")}
	fake.readinessBranchRules = []any{map[string]any{"type": "pull_request", "parameters": map[string]any{"required_approving_review_count": 1}}}
	primeClock := clocktest.New(windowTestStart)
	r.clock = primeClock
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	r.WithGitHubReadiness([]string{early})
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	primeClock.Set(windowTestStart.Add(2 * time.Minute))
	r.WithGitHubReadiness([]string{late})
	if err := r.sweepGitHubReadiness(ctx); err != nil {
		t.Fatal(err)
	}
	r.WithGitHubReadiness([]string{early, late})
	logs := &lockedBuffer{}
	r.logger = slog.New(slog.NewJSONHandler(logs, nil))
	complete := func(repo string) int {
		return len(slices.DeleteFunc(loggedRecords(logs), func(record map[string]any) bool {
			return record["msg"] != "dispatch: merge window readiness census" || record["repo"] != repo || record["complete"] != true
		}))
	}
	first := windowTestStart.Add(windowReadinessSweepInterval)
	clock := startReadinessLoop(t, r, windowReadinessSweepLease, func(ctx context.Context, leases duty.Leases) {
		go r.runGitHubReadinessSweep(ctx, leases, first)
	})
	clock.AwaitArmedAt(t, "the first sweep", first)
	clock.Set(first)
	testwait.Until(t, "a complete read of "+early+" in the first sweep", func() (int, bool) {
		n := complete(early)
		return n, n == 1
	})
	lateDue := windowTestStart.Add(2*time.Minute + windowReadinessSweepInterval)
	testwait.Until(t, "the read of "+late+" waiting for its own time, or reading", func() (any, bool) {
		armed, reads := slices.ContainsFunc(clock.Armed(), lateDue.Equal), complete(late)
		return fmt.Sprintf("armed=%t reads=%d", armed, reads), armed || reads != 0
	})
	if n := complete(late); n != 0 {
		t.Fatalf("the first sweep read %s %d times at %v; want it to wait for %v", late, n, first, lateDue)
	}
	clock.Set(lateDue)
	testwait.Until(t, "a complete read of "+late+" at its own time", func() (int, bool) {
		n := complete(late)
		return n, n == 1
	})
	awaitLeaseLine(t, logs, "dispatch duty: leased pass ran", windowReadinessSweepLease)
	clock.AwaitArmedAt(t, "the next sweep five minutes after the read of "+early+" began", first.Add(windowReadinessSweepInterval))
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
