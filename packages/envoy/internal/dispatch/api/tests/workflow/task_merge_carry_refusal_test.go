//go:build testhooks

package workflow_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// TestTheImplementerCannotCarryAPassToItsOwnMergeOfMain is the rule that an implementer does not
// authorize reuse for its own merge. The rig's join (the task that delivers the pull request)
// reported H from session-approval-joiner, and the tester passed H from session-approval-tester,
// with proof's pass recorded at H. The pull request's head then moves to F, a merge of main alone
// into H. The joiner's session carries proof's pass from H to F: Dispatch answers 409
// CARRY_BY_IMPLEMENTER, on the dry run too, and stores no result at F, since its accepted report
// delivered H to the pull request. Dispatch takes that from its stored attempt, report and launch,
// not from the call. The tester's session, whose report at H is a checker's and delivered nothing,
// then carries the same pass, and Dispatch records it at F.
//
// Negative controls: refusing no session (the refusal's early return taken for every caller)
// lets the joiner's carry through; matching every accepted report at H on the pull request, not
// only a report of a task that produces the work, refuses the tester too.
func TestTheImplementerCannotCarryAPassToItsOwnMergeOfMain(t *testing.T) {
	t.Parallel()
	r := newApprovalCommitRig(t)
	f := r.f
	r.readHead(t, r.forward, "main")
	r.useRangeWorkerForResultWrites()
	r.setRangeBase(t, r.base)
	r.Settle(t)

	carry := map[string]any{
		"check": "proof", "commit": r.forward, "carried_from": r.reported,
		"reason": "The merge of main changed no file that proof exercises.",
	}
	joiner := sessionToken(t, f, "session-approval-joiner")
	for _, route := range []string{"/result-carries/dry-run", "/result-carries"} {
		refused := apitest.WantStatus(t, "the joiner carries proof's pass to its merge of main through "+route,
			f.Call(t, http.MethodPost, route, joiner, carry), http.StatusConflict)
		apitest.WantCode(t, refused, "CARRY_BY_IMPLEMENTER")
	}
	if stored := apitest.CountRows(t, f.Database, `select count(*) from check_results where commit_sha = $1`, r.forward); stored != 0 {
		t.Fatalf("Dispatch stored %d check results at the merge of main %s after it refused the joiner's carry", stored, r.forward)
	}

	tester := sessionToken(t, f, "session-approval-tester")
	carried := apitest.WantStatus(t, "the tester carries proof's pass to the merge of main",
		f.Call(t, http.MethodPost, "/result-carries", tester, carry), http.StatusCreated)
	recorded := apitest.DecodeBody[apitest.RecordedResult](t, carried).Result
	if recorded.CommitSHA != r.forward || recorded.Verdict != "pass" || recorded.Session != "session-approval-tester" {
		t.Fatalf("the tester's carry is %+v (%s); want a pass at %s by session-approval-tester", recorded, carried.Body, r.forward)
	}

	t.Run("later_source_keeps_its_implementer", func(t *testing.T) {
		if count, _ := r.sourceCarries(t, r.forward); count != 0 {
			t.Fatal("the fixture already recorded the delivered work at the earlier merge")
		}
		base := r.h.Origin.Commit(t, r.worktree, r.base, "Move main again", map[string]string{"main-again.txt": "main moved again\n"})
		tree := r.git(t, "merge-tree", "--write-tree", r.forward, base)
		head := r.git(t, "commit-tree", tree, "-p", r.forward, "-p", base, "-m", "Merge main again")
		r.h.Origin.Push(t, r.worktree, base, head)
		r.readHead(t, head, "main")
		r.setRangeBase(t, base)
		carry["commit"], carry["carried_from"] = head, r.forward
		for _, route := range []string{"/result-carries/dry-run", "/result-carries"} {
			apitest.RequireRefused(t, f.Call(t, http.MethodPost, route, joiner, carry), http.StatusConflict, "CARRY_BY_IMPLEMENTER")
		}
		r.requireRangeResultCount(t, head, 0)
		t.Run("after_the_join_slot_takes_a_retry", func(t *testing.T) {
			ordinary := r.h.Origin.Commit(t, r.worktree, head, "Return the join for ordinary work", map[string]string{"ordinary.txt": "ordinary work\n"})
			r.readHead(t, ordinary, "main")
			r.Settle(t)
			r.requireReturned(t, ordinary)
			if retry := f.Take(t, "join", f.Team); retry == r.join || apitest.TaskAttemptIn(t, f.Workflow(t), retry).Report != nil {
				t.Fatalf("expected an unreported replacement for %s, got %s", r.join, retry)
			}
			r.readHead(t, head, "main")
			r.setRangeBase(t, base)
			for _, route := range []string{"/result-carries/dry-run", "/result-carries"} {
				apitest.RequireRefused(t, f.Call(t, http.MethodPost, route, joiner, carry), http.StatusConflict, "CARRY_BY_IMPLEMENTER")
			}
			r.requireRangeResultCount(t, head, 0)
		})
		apitest.WantStatus(t, "the tester carries the earlier merge's pass",
			f.Call(t, http.MethodPost, "/result-carries", tester, carry), http.StatusCreated)
		r.requireRangeResultCount(t, head, 1)
	})
}

// TestTheImplementerCannotCarryThroughAnotherPullRequestAtBothHeads: a second pull request of the
// same destination holds the same source and target heads and sorts first. The joiner's report
// names the rig's pull request, and its commit is in the source, so its carry is still refused.
func TestTheImplementerCannotCarryThroughAnotherPullRequestAtBothHeads(t *testing.T) {
	t.Parallel()
	r := newApprovalCommitRig(t)
	f := r.f
	r.readHead(t, r.forward, "main")
	r.useRangeWorkerForResultWrites()
	r.setRangeBase(t, r.base)
	r.Settle(t)
	r.prove(t, r.forward)
	base := r.h.Origin.Commit(t, r.worktree, r.base, "Move main again", map[string]string{"main-again.txt": "main moved again\n"})
	tree := r.git(t, "merge-tree", "--write-tree", r.forward, base)
	head := r.git(t, "commit-tree", tree, "-p", r.forward, "-p", base, "-m", "Merge main again")
	r.h.Origin.Push(t, r.worktree, base, head)
	r.readHead(t, head, "main")
	r.setRangeBase(t, base)
	const other = apitest.SettlementPull - 1
	apitest.WriteHeadOnBase(t, f.Database, mergewindowtest.Repo, other, r.forward, "open", f.Issue.Key, "main")
	r.h.Exec(`insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, $2, $3, now())`,
		mergewindowtest.Repo, other, r.forward)
	apitest.WriteHeadOnBase(t, f.Database, mergewindowtest.Repo, other, head, "open", f.Issue.Key, "main")
	r.h.Exec(`update pull_request_heads set attribution_complete = true,
		verified_head_repository = repo, verified_repository_head_sha = head_sha, verified_repository_event_at = event_at,
		verified_repository_pull_repository_id = pull_repository_id, verified_repository_pull_request_id = pull_request_id,
		base_sha = $3, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
		where repo = $1 and number = $2`, mergewindowtest.Repo, other, base)

	carry := map[string]any{
		"check": "proof", "commit": head, "carried_from": r.forward,
		"reason": "The merge of main changed no file that proof exercises.",
	}
	joiner := sessionToken(t, f, "session-approval-joiner")
	for _, route := range []string{"/result-carries/dry-run", "/result-carries"} {
		apitest.RequireRefused(t, f.Call(t, http.MethodPost, route, joiner, carry), http.StatusConflict, "CARRY_BY_IMPLEMENTER")
	}
	r.requireRangeResultCount(t, head, 0)
	tester := sessionToken(t, f, "session-approval-tester")
	apitest.WantStatus(t, "the tester carries the pass to the shared head",
		f.Call(t, http.MethodPost, "/result-carries", tester, carry), http.StatusCreated)
	r.requireRangeResultCount(t, head, 1)
}

func TestPossibleAuthorCannotCarryFromAnotherSession(t *testing.T) {
	t.Parallel()
	r := newApprovalCommitRig(t)
	f := r.f
	r.readHead(t, r.forward, "main")
	r.useRangeWorkerForResultWrites()
	r.setRangeBase(t, r.base)
	r.Settle(t)
	apitest.SeedExec(t, f.Database, "retain the converted definition and the older launch type", `
		update workflow_task_attempts
		set task = task || '{"attests":["previous-work"],"type":"implementation","launch_role_types":{"1":"implementation"}}'::jsonb
		where issue_key = $1 and id = $2`, f.Issue.Key, r.join)
	apitest.SeedExec(t, f.Database, "record another authenticated session for the same agent", `
		update workflow_run_launches set agent_key = 'repository-author'
		where issue_key = $1 and run_id in ($2, $3)`, f.Issue.Key, r.join, r.accept)

	carry := map[string]any{
		"check": "proof", "commit": r.forward, "carried_from": r.reported,
		"reason": "The merge of main changed no file that proof exercises.",
	}
	original := sessionToken(t, f, "session-approval-joiner")
	replacement := f.Worker(t, "session-author-reappeared")
	claim := "legion-" + strings.ToLower(core.LegionProjectOfForTest(f.Issue.Key)) + "-" + strings.ToLower(f.Issue.Key) + "-repository-author"
	apitest.WantStatus(t, "record the same claim in a session without a launch", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "implementer", Session: replacement.Token, Claim: claim}}}), http.StatusOK)
	for _, tc := range []struct {
		name   string
		caller testserver.TourCaller
	}{
		{"original session", original},
		{"new session with a bound launch", r.owner},
		{"new session with the same proven claim", replacement},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refused := apitest.WantStatus(t, "the possible author carries the pass to its own work",
				f.Call(t, http.MethodPost, "/result-carries/dry-run", tc.caller, carry), http.StatusConflict)
			apitest.WantCode(t, refused, "CARRY_BY_IMPLEMENTER")
		})
	}
	independent := sessionToken(t, f, "session-approval-tester")
	apitest.WantStatus(t, "the independent tester carries the pass",
		f.Call(t, http.MethodPost, "/result-carries", independent, carry), http.StatusCreated)
}

func TestUnrelatedHistoricalAuthorCanCarryAResult(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		sameHistory bool
	}{
		{name: "force_push_removed_the_contribution"},
		{name: "known_pull_ids_disagree", sameHistory: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newApprovalCommitRig(t)
			f := r.f
			r.useRangeWorkerForResultWrites()
			parent := r.base
			if tc.sameHistory {
				parent = r.reported
				apitest.SeedExec(t, f.Database, "a historical report names a different pull ID without a repository ID", `
					update workflow_run_reports set pull_repository_id = 0, pull_request_id = pull_request_id + 1
					where issue_key = $1 and id = $2`, f.Issue.Key, r.receipt)
			}
			source := r.h.Origin.Commit(t, r.worktree, parent, "Replace the contribution", map[string]string{"replacement.txt": "independent work\n"})
			if contains := r.git(t, "merge-base", r.reported, source) == r.reported; contains != tc.sameHistory {
				t.Fatalf("the replacement has original work in its ancestry=%t, want %t", contains, tc.sameHistory)
			}
			r.readHead(t, source, "main")
			r.prove(t, source)
			base := r.h.Origin.Commit(t, r.worktree, r.base, "Advance main", map[string]string{"destination.txt": "destination work\n"})
			tree := r.git(t, "merge-tree", "--write-tree", source, base)
			head := r.git(t, "commit-tree", tree, "-p", source, "-p", base, "-m", "Merge main into the replacement")
			r.h.Origin.Push(t, r.worktree, base, head)
			r.readHead(t, head, "main")
			r.setRangeBase(t, base)
			caller := sessionToken(t, f, "session-approval-joiner")
			carry := map[string]any{"check": "proof", "commit": head, "carried_from": source, "reason": "The destination merge leaves the check's inputs unchanged."}
			apitest.WantStatus(t, "preview a carry by the independent historical author", f.Call(t, http.MethodPost, "/result-carries/dry-run", caller, carry), http.StatusOK)
			r.requireRangeResultCount(t, head, 0)
			apitest.WantStatus(t, "record a carry by the independent historical author", f.Call(t, http.MethodPost, "/result-carries", caller, carry), http.StatusCreated)
			r.requireRangeResultCount(t, head, 1)
		})
	}
}

// sessionToken is a second broker token of the rig's agent session: the rig keeps none of the
// callers it made for the joiner and the tester, and a token answers for one DPoP key alone.
func sessionToken(t *testing.T, f testserver.TaskSettlementFixture, session string) testserver.TourCaller {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Projects, answer.Session = []string{core.LegionProjectOfForTest(f.Issue.Key)}, session
	token := session + "-carry"
	f.BrokerSays(token, answer)
	return testserver.TourCaller{Token: token, Broker: caller}
}
