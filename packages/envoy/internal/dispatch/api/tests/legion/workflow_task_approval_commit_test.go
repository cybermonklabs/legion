//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestAnOrdinaryNewHeadSendsTheDeliveryBackAndItsChecksRunAgain is v-approval-commit on the
// task-form scheduler. Task join (merges) delivers pull request settlementPull at H; review and
// test (a tester whose check set is the Verification check proof) attest join, and accept (the
// owner's acceptance) needs review and test. The three pass at H, the tester on proof's recorded
// pass at H. Then one event comes before the merge, and the check-states settler, which the head
// row's triggers owe, settles the issue.
//
// In cases 1, 2, 3, 7 and 10, in case 11 (an own commit, then a merge of main) and in case 12 (a
// merge of another task's head; v-conflict-merge: "In case 4 Dispatch marks the tester's,
// reviewer's and owner's passes stale.") the head is no forward merge alone of the reported commit: join's receipt becomes stale,
// no old pass stands, only join is ready, and the gate refuses; GitHub approvals of the new head
// (case 1) pass nothing. join runs again once and reports the new head; the gate then names
// task_check:review and task_check:test; review, test and then accept run again, each once,
// launched at the new head on the new join attempt (test on proof's pass at the new head); and
// the gate then passes. In cases 4, 5, 6, 8 and 9 the receipt stays pass, every pass stands (the
// tester's on its check set at H), no slot is ready and no attempt is added. Case 8 merges a main
// whose change conflicts with the reported commit and resolves it by hand. Case 9b merges a main
// newer than the recorded base_sha. The settler leaves the decision open until the base moves.
//
// Red controls (approval-commit dir): rc0 returnUncarriedTaskHeads does nothing (the stale rows
// and case 9b fail); rc0w the settler does not call it (the stale rows fail before the direct
// call, and case 9b makes no branch read); rc1 an APPROVED
// write-access review at the head keeps the pass (case 1 fails); rc2 a dismissal or a request for
// changes at the head returns the delivery (cases 5 and 6 fail); rc3 a pull request off the
// default branch returns the delivery (case 4 fails); rc4 every moved head counts as ordinary
// (cases 8 and 9 fail); rc5 only a commit with a step trailer counts (no event commit has one,
// so the stale rows fail, and so does every row of TestTheReturnComparesOnlyStoredRowsUnderTheIssueLock); rc6
// every two-parent merge counts as a forward merge of main (cases 11 and 12 fail); rc7 the read
// against a recorded base behind the branch is trusted (case 9b fails); rc9 the held issue is
// never owed when the base moves (case 9b fails); rc10 a tester's pass stands without its input (the stale rows
// fail).
func TestAnOrdinaryNewHeadSendsTheDeliveryBackAndItsChecksRunAgain(t *testing.T) {
	t.Parallel()
	type event func(t *testing.T, r *approvalCommitRig) string
	ordinary := func(message string) event {
		return func(t *testing.T, r *approvalCommitRig) string {
			return r.h.Origin.Commit(t, r.worktree, r.reported, message, map[string]string{"own.txt": message + "\n"})
		}
	}
	review := func(state string) event {
		return func(t *testing.T, r *approvalCommitRig) string {
			r.h.Exec(`insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
				values ($1, $2, $3, $4, $5, $6, now(), true)`, mergewindowtest.Repo, apitest.SettlementPull, "carol", 9100+len(state), state, r.reported)
			return r.reported
		}
	}
	for _, c := range []struct {
		name  string
		stale bool
		event event
	}{
		{"case1_new_commit_then_github_approvals", true, func(t *testing.T, r *approvalCommitRig) string {
			moved := ordinary("The implementer's new commit")(t, r)
			for i, reviewer := range []string{"dispatch-review[bot]", "alice"} {
				r.h.Exec(`insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
					values ($1, $2, $3, $4, 'APPROVED', $5, now(), true)`, mergewindowtest.Repo, apitest.SettlementPull, reviewer, 9001+i, moved)
			}
			return moved
		}},
		{"case2_force_push_of_the_same_tree", true, func(t *testing.T, r *approvalCommitRig) string {
			same := r.git(t, "commit-tree", r.reported+"^{tree}", "-p", r.base, "-m", "The same tree, force-pushed")
			r.h.Origin.Push(t, r.worktree, same)
			return same
		}},
		{"case3_rebase_on_main", true, func(t *testing.T, r *approvalCommitRig) string {
			tree := r.git(t, "merge-tree", "--write-tree", r.base, r.reported)
			rebased := r.git(t, "commit-tree", tree, "-p", r.base, "-m", "The work, rebased on main")
			r.h.Origin.Push(t, r.worktree, rebased)
			return rebased
		}},
		{"case4_base_branch_change", false, func(t *testing.T, r *approvalCommitRig) string {
			r.readHead(t, r.reported, "release")
			return r.reported
		}},
		{"case5_dismissed_review", false, review("DISMISSED")},
		{"case6_changes_requested", false, review("CHANGES_REQUESTED")},
		{"case7_reviewer_agent_commit", true, ordinary("The reviewer's agent pushes after its pass")},
		{"case8_conflicting_forward_merge_of_main", false, func(t *testing.T, r *approvalCommitRig) string {
			changed := strings.Fields(r.git(t, "diff", "--name-only", r.base+"..."+r.reported))
			if len(changed) == 0 {
				t.Fatalf("the reported commit %s changes no file against main %s", r.reported, r.base)
			}
			main := r.h.Origin.Commit(t, r.worktree, r.base, "main changes "+changed[0], map[string]string{changed[0]: "main's version\n"})
			r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, main, mergewindowtest.Repo)
			r.base = main
			resolved := r.tree(t, r.reported+"^{tree}", changed[0], "resolved by hand\n")
			merge := r.git(t, "commit-tree", resolved, "-p", r.reported, "-p", main, "-m", "Merge main, resolving "+changed[0])
			r.h.Origin.Push(t, r.worktree, merge)
			return merge
		}},
		{"case9_merge_of_main_that_changes_b_go", false, func(t *testing.T, r *approvalCommitRig) string {
			// The reported commit already holds the rig's main, so main moves first: a merge must
			// bring main's new commit in to be a merge of main (R27). A second parent that the
			// branch already holds, beside an edit of its own, is an ordinary commit to the conflict
			// worker (addsBaseAncestry), and its pass would rightly go stale.
			main := r.h.Origin.Commit(t, r.worktree, r.base, "main moves before the merge", map[string]string{"main_moved.txt": "moved\n"})
			r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, main, mergewindowtest.Repo)
			r.base = main
			tree := r.git(t, "merge-tree", "--write-tree", r.base, r.reported)
			changed := r.tree(t, tree, "b.go", "package b\n\nconst Changed = true\n")
			merge := r.git(t, "commit-tree", changed, "-p", r.reported, "-p", r.base, "-m", "Merge main, and change b.go")
			r.h.Origin.Push(t, r.worktree, merge)
			return merge
		}},
		{"case9b_merge_of_main_newer_than_recorded_base", false, func(t *testing.T, r *approvalCommitRig) string {
			next := r.h.Origin.Commit(t, r.worktree, r.base, "main moves past the recorded base", map[string]string{"main_next.txt": "next\n"})
			r.tip = next
			tree := r.git(t, "merge-tree", "--write-tree", next, r.reported)
			merge := r.git(t, "commit-tree", tree, "-p", r.reported, "-p", next, "-m", "Merge a main newer than the recorded base")
			r.h.Origin.Push(t, r.worktree, merge)
			return merge
		}},
		{"case10_person_commit", true, ordinary("A person's commit on the task's branch")},
		{"case11_own_commit_then_merge_of_main", true, func(t *testing.T, r *approvalCommitRig) string {
			own := ordinary("An own commit before a merge of main")(t, r)
			tree := r.git(t, "merge-tree", "--write-tree", r.base, own)
			merge := r.git(t, "commit-tree", tree, "-p", own, "-p", r.base, "-m", "Merge main after an own commit")
			r.h.Origin.Push(t, r.worktree, merge)
			return merge
		}},
		{"case12_merge_of_another_tasks_head", true, func(t *testing.T, r *approvalCommitRig) string {
			other := r.h.Origin.Commit(t, r.worktree, r.base, "Task B's head", map[string]string{"task_b.txt": "B\n"})
			tree := r.git(t, "merge-tree", "--write-tree", r.reported, other)
			merge := r.git(t, "commit-tree", tree, "-p", r.reported, "-p", other, "-m", "Merge task B's head")
			r.h.Origin.Push(t, r.worktree, merge)
			return merge
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newApprovalCommitRig(t)
			moved := c.event(t, r)
			if moved != r.reported && c.name != "case4_base_branch_change" {
				r.readHead(t, moved, "main")
			}
			before := r.branchReads.Load()
			r.Settle(t)
			if c.stale {
				r.requireReturned(t, moved)
				return
			}
			if c.name == "case9b_merge_of_main_newer_than_recorded_base" {
				r.requireHeldBranchWake(t, moved, before)
				return
			}
			held, err := api.GateReaderReturnUncarriedTaskHeadsForTest((*api.CheckStatesSettlerTaskGateForTest(r.settler)), t.Context(), r.f.Issue.Key)
			if err != nil || held {
				t.Fatalf("the direct return at %s answered held=%t, %v; want not held", moved, held, err)
			}
			r.requireStanding(t, moved, false)
		})
	}
}

func (r *approvalCommitRig) requireHeldBranchWake(t *testing.T, head string, before int32) {
	t.Helper()
	r.requireStanding(t, head, false)
	if got := r.branchReads.Load() - before; got != 1 {
		t.Fatalf("the first settle made %d branch reads, want 1 to discover the base mismatch", got)
	}
	if marks := r.retryMarks(t); marks != 0 {
		t.Errorf("a held decision left %d timed retry marks, want none", marks)
	}
	r.h.Exec(`update check_states_owed set due_at = now() where issue_key = $1 and failures > 0`, r.f.Issue.Key)
	r.Settle(t)
	if got := r.branchReads.Load() - before; got != 1 {
		t.Errorf("the idle settle left %d branch reads, want the original 1", got)
	}
	r.h.Exec(`delete from workflow_task_attempt_inputs where issue_key = $1 and not attests`, r.f.Issue.Key)
	if marks := apitest.MarksOf(t, r.f.Database, r.f.Issue.Key); marks != 0 {
		t.Errorf("before the base moved there were %d check-state marks, want none", marks)
	}
	beforeWake := r.branchReads.Load()
	r.recordBasePush(t)
	r.Settle(t)
	if got := r.branchReads.Load() - beforeWake; got != 1 {
		t.Errorf("the base move made %d branch reads, want 1", got)
	}
	if decision := r.Decision(t); decision != "pass" {
		t.Fatalf("the merge of the now-recorded base left the join receipt %q, want pass", decision)
	}
	t.Logf("branch reads through idle replay = %d, through base move = %d", beforeWake-before, r.branchReads.Load()-before)
}

func TestAQueueReadWakesAHeldCheckWhenTheBranchReturnsToTheRecordedBase(t *testing.T) {
	t.Parallel()
	r := newApprovalCommitRig(t)
	head := r.headWhileMainIsAhead(t)
	before := r.branchReads.Load()
	r.Settle(t)
	if got := r.Decision(t); got != "pass" {
		t.Fatalf("the mismatched base left the decision %q, want pass", got)
	}
	r.tip = r.base
	client := r.h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: apitest.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/repos/"+mergewindowtest.Repo+"/rules/branches/main") {
			return nil, fmt.Errorf("fixture refused the rules read after the queue")
		}
		return http.DefaultTransport.RoundTrip(req)
	})}))
	window := delivery.NewWindowReconcile(r.f.Database.Pool, client, r.h.CI, []string{mergewindowtest.Repo}, nil)
	readQueue := func() {
		t.Helper()
		before := len(r.h.GitHub.GraphQLQueries())
		if err := window.Pass(t.Context()); err == nil || !strings.Contains(err.Error(), "fixture refused the rules read after the queue") {
			t.Fatalf("the window pass answered %v, want the refusal after the queue read", err)
		}
		reads := 0
		for _, query := range r.h.GitHub.GraphQLQueries()[before:] {
			if strings.Contains(query, "mergeQueue") {
				reads++
			}
		}
		if reads != 1 {
			t.Fatalf("the window pass made %d queue reads, want 1", reads)
		}
	}
	readQueue()
	if marks := apitest.MarksOf(t, r.f.Database, r.f.Issue.Key); marks != 0 {
		t.Fatalf("the fresh hold left %d check-state marks, want none", marks)
	}
	r.h.Exec(`update check_state_base_waits set check_after = now() - interval '1 second' where issue_key = $1`, r.f.Issue.Key)
	readQueue()
	if marks := apitest.MarksOf(t, r.f.Database, r.f.Issue.Key); marks != 1 {
		t.Fatalf("the queue confirmed the original base and left %d check-state marks, want 1", marks)
	}
	r.Settle(t)
	if got := r.branchReads.Load() - before; got != 2 {
		t.Errorf("the initial hold and its wake made %d branch reads, want 2", got)
	}
	if got := r.Decision(t); got != "stale" {
		t.Errorf("the ordinary head %s left the decision %q after the wake, want stale", head, got)
	}
}

func TestABaseMoveDuringHoldRegistrationOwesTheCheckAgain(t *testing.T) {
	t.Parallel()
	r := newApprovalCommitRig(t)
	head := r.headWhileMainIsAhead(t)
	r.h.Exec(`delete from workflow_task_attempt_inputs where issue_key = $1 and not attests`, r.f.Issue.Key)
	r.beforeBranchAnswer = func() {
		r.beforeBranchAnswer = nil
		r.recordBasePush(t)
	}
	before := r.branchReads.Load()
	more, err := api.CheckStatesSettlerSettleRoundForTest(r.settler, t.Context(), r.f.Issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.branchReads.Load() - before; got != 1 {
		t.Fatalf("the first settle made %d branch reads, want 1", got)
	}
	if marks := apitest.MarksOf(t, r.f.Database, r.f.Issue.Key); !more || marks != 1 {
		t.Fatalf("the move before registration left %d marks and more=%v, want one immediate check-state mark", marks, more)
	}
	r.Settle(t)
	if got := r.branchReads.Load() - before; got != 2 {
		t.Errorf("the initial hold and its retry made %d branch reads, want 2", got)
	}
	if got := r.Decision(t); got != "stale" {
		t.Errorf("the ordinary head %s left the decision %q after the move, want stale", head, got)
	}
}

func (r *approvalCommitRig) headWhileMainIsAhead(t *testing.T) string {
	t.Helper()
	r.tip = r.h.Origin.Commit(t, r.worktree, r.base, "main moves past the recorded base", map[string]string{"main_next.txt": "next\n"})
	head := r.h.Origin.Commit(t, r.worktree, r.reported, "An ordinary commit", map[string]string{"own.txt": "own\n"})
	r.readHead(t, head, "main")
	return head
}

func (r *approvalCommitRig) recordBasePush(t *testing.T) {
	t.Helper()
	payload := fmt.Sprintf(`{"kind":"push","repo":%q,"ref":"refs/heads/main","before":%q,"after":%q,"forced":"false","code_owners_owed":"false"}`, mergewindowtest.Repo, r.base, r.tip)
	wrote, err := delivery.RecordWindowEnvelope(t.Context(), r.f.Database.Pool, []string{mergewindowtest.Repo}, payload)
	if err != nil || !wrote {
		t.Fatalf("record the default-branch push: wrote=%v, error=%v", wrote, err)
	}
	r.base = r.tip
}

// TestTheReturnComparesOnlyStoredRowsUnderTheIssueLock makes the reads of a return with no lock
// held (ordinaryTaskHead: the carries, GitHub's branch head and the conflict worker), then changes
// a stored row they were made from, then writes the return under the issue lock (returnTaskHead).
// With nothing changed the return writes join's receipt stale and makes join ready. A carry of the
// head recorded after the reads, or a move of the recorded base after them, makes the write
// answer moved and write nothing: join's receipt stays pass and every pass stands.
//
// The head write leaves a check-scope mark (check_state_pull_scope_owed). Until the settler
// publishes the scope it owes, no check set of the issue is current, so the tester's pass waits
// (TaskWorkflow.TestingDecision). The settler's round publishes after its return (settleRound),
// so the moved rows read the passes after that publication, made with no return (publish).
//
// Red control: rc8-lock-trusts-the-outside-reads compares the open head alone under the lock; the
// carry_recorded and base_moved rows then write the stale receipt.
func TestTheReturnComparesOnlyStoredRowsUnderTheIssueLock(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(t *testing.T, r *approvalCommitRig, moved string)
	}{
		{"nothing_changed", nil},
		{"carry_recorded_after_the_reads", func(t *testing.T, r *approvalCommitRig, moved string) {
			r.h.Exec(`insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
				values ($1, $2::uuid, $3, $4, 'main', $5, $6)`, r.f.Issue.Key, r.receipt, mergewindowtest.Repo, apitest.SettlementPull, r.base, moved)
		}},
		{"base_moved_after_the_reads", func(t *testing.T, r *approvalCommitRig, moved string) {
			next := r.h.Origin.Commit(t, r.worktree, r.base, "main moves after the reads", map[string]string{"main_late.txt": "late\n"})
			r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, next, mergewindowtest.Repo)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newApprovalCommitRig(t)
			moved := r.h.Origin.Commit(t, r.worktree, r.reported, "An ordinary commit", map[string]string{"own.txt": "own\n"})
			r.readHead(t, moved, "main")
			gate := (*api.CheckStatesSettlerTaskGateForTest(r.settler))
			snapshot, err := api.ServerReadIssueWorkflowForTest(api.GateReaderSForTest(gate), t.Context(), r.f.Issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			producer := api.UncarriedTaskProducerForTest(snapshot.TaskWorkflow, mergewindowtest.Repo, apitest.SettlementPull, moved)
			if producer == nil || producer.ID != r.join || producer.Report == nil || producer.Report.ID != r.receipt {
				t.Fatalf("the producer read before the lock is %+v; want join's attempt %s with receipt %s", producer, r.join, r.receipt)
			}
			ordinary, unknown, err := api.GateReaderOrdinaryTaskHeadForTest(gate, t.Context(), r.f.Issue.Key, mergewindowtest.Repo, r.base, "main", producer.Report.Commit, moved)
			if err != nil || !ordinary || unknown {
				t.Fatalf("the reads before the lock answered ordinary=%t unknown=%t, %v; want an ordinary head", ordinary, unknown, err)
			}
			if c.change != nil {
				c.change(t, r, moved)
			}
			got, err := api.GateReaderReturnTaskHeadForTest(gate, t.Context(), r.f.Issue.Key, mergewindowtest.Repo, apitest.SettlementPull, moved, r.base, producer)
			if err != nil || got != (c.change != nil) {
				t.Fatalf("the write under the lock answered moved=%t, %v; want moved=%t", got, err, c.change != nil)
			}
			if c.change != nil {
				r.Publish(t)
				r.requireStanding(t, moved, false)
				return
			}
			if decision := r.Decision(t); decision != "stale" {
				t.Fatalf("join's receipt %s is %q after the return; want stale", r.receipt, decision)
			}
			if ready := approvalReady(r.f.Workflow(t)); !slices.Equal(ready, []string{"join"}) {
				t.Fatalf("ready after the return = %q; want join alone", ready)
			}
		})
	}
}

// TestASameHeadCorrectionOrCancellationReachesTheGateAndKeepsTheDelivery changes the review's pass
// at the head it passed, through the production routes, and reads the gate (ResultsAt) after
// each step. The head never moves, so the delivery is never sent back: join's receipt stays pass,
// join keeps its one attempt, and the return answers not held.
//
//   - same_head_correction: the report-returns route refuses the review's receipt with 409
//     RUN_REPORT_CONFLICT, because a task receipt can be applied but never returned
//     (workflowstore.SetRunReportDisposition). The receipt stays accepted with decision pass, the
//     review's pass stands, and the gate passes at H. A task launch holds one current receipt
//     and a later launch of the same attempt cannot replace it (acceptRunReport), so the task
//     path has no correction of a pass at the same head.
//   - same_head_cancellation: the daemon applies the review's pass, then retires its launch 1 with
//     cancel=true. The receipt stays applied with decision pass, the launch is retired, the pass
//     still stands, and the gate passes at H.
//
// Red controls: rc11-task-receipt-returns lets SetRunReportDisposition return a task receipt
// (same_head_correction fails: the return route answers 200); rc12-cancel-withdraws-the-pass
// stops a pass from standing when its launch is retired (same_head_cancellation fails).
func TestASameHeadCorrectionOrCancellationReachesTheGateAndKeepsTheDelivery(t *testing.T) {
	for _, change := range []string{"same_head_correction", "same_head_cancellation"} {
		t.Run(change, func(t *testing.T) {
			r := newApprovalCommitRig(t)
			f, head := r.f, r.reported
			r.requireGate(t, "before the "+change, head, true)
			switch change {
			case "same_head_correction":
				refused := apitest.WantStatus(t, "the return route refuses the review's task receipt", f.Call(t, http.MethodPut,
					"/runs/"+r.review+"/report-returns/"+r.reviewReceipt, f.Daemon, map[string]any{"reason": "The review body needs a correction"}),
					http.StatusConflict)
				if code, _ := testserver.RefusalOf(t, refused); code != apicode.RunReportConflict.Name() {
					t.Fatalf("the return route refused the review's task receipt with %q; want %s", code, apicode.RunReportConflict.Name())
				}
				if state, decision := r.reportRow(t, r.reviewReceipt); state != report.Accepted || decision != "pass" {
					t.Fatalf("after the refused return the review receipt %s is %s with decision %q; want accepted and pass", r.reviewReceipt, state, decision)
				}
			case "same_head_cancellation":
				apitest.WantStatus(t, "the daemon applies the review's pass", f.Call(t, http.MethodPut,
					"/runs/"+r.review+"/report-applications/"+r.reviewReceipt, f.Daemon, nil), http.StatusOK)
				apitest.WantStatus(t, "the daemon cancels the review's launch", f.Call(t, http.MethodDelete,
					"/runs/"+r.review+"/launches/1?cancel=true", f.Daemon, nil), http.StatusOK)
				r.Settle(t)
				if state, decision := r.reportRow(t, r.reviewReceipt); state != report.Applied || decision != "pass" {
					t.Fatalf("the review receipt %s is %s with decision %q after the cancellation; want applied and pass", r.reviewReceipt, state, decision)
				}
				a := apitest.TaskAttemptIn(t, f.Workflow(t), r.review)
				if launch := a.LatestLaunch(); launch == nil || launch.Number != 1 || !launch.Retired || !a.PassStands ||
					a.Report == nil || a.Report.ID != r.reviewReceipt {
					t.Fatalf("the review's attempt after the cancellation = %+v; want its pass %s standing on retired launch 1", a, r.reviewReceipt)
				}
			}
			r.requireGate(t, "after the "+change, head, true)
			r.requireDeliveryKept(t, head)
			r.requireStanding(t, head, false)
		})
	}
}

// requireDeliveryKept requires that join's delivery at head was not sent back: its receipt is
// pass, it has one attempt, it is not ready, and the return answers not held and writes nothing.
func (r *approvalCommitRig) requireDeliveryKept(t *testing.T, head string) {
	t.Helper()
	held, err := api.GateReaderReturnUncarriedTaskHeadsForTest((*api.CheckStatesSettlerTaskGateForTest(r.settler)), t.Context(), r.f.Issue.Key)
	if err != nil || held {
		t.Fatalf("the return at the unchanged head %s answered held=%t, %v; want not held", head, held, err)
	}
	if decision := r.Decision(t); decision != "pass" {
		t.Fatalf("join's receipt %s is %q at the unchanged head %s; want pass", r.receipt, decision, head)
	}
	w := r.f.Workflow(t)
	if got := approvalAttempts(w, "join"); !slices.Equal(got, []string{r.join}) || slices.Contains(approvalReady(w), "join") {
		t.Fatalf("join at the unchanged head %s has attempts %q and ready %q; want %s alone and not ready", head, got, approvalReady(w), r.join)
	}
}

type approvalCommitRig struct {
	f                                   testserver.TaskSettlementFixture
	h                                   *mergewindowtest.Harness
	worktree, base, reported            string
	forward, tip                        string
	branchReads                         atomic.Int32
	beforeBranchAnswer                  func()
	gate                                *api.GateReader
	settler, publisher                  *api.CheckStatesSettlerForTest
	join, review, test, accept          string
	receipt, reviewReceipt, testReceipt string
	reviewBinding                       string
	reviewer, owner                     testserver.TourCaller
}

func newApprovalCommitRig(t *testing.T) *approvalCommitRig {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	r := &approvalCommitRig{f: testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}}
	f := r.f
	r.h = mergewindowtest.NewHarness(t, f.Database)
	repo := mergewindowtest.Repo
	rig.ServeTaskPullIdentity(repo, apitest.SettlementPull)
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
	r.forward = r.h.Origin.SHA("m_apart")
	r.worktree = r.h.Origin.Clone(t)
	r.reported = r.git(t, "rev-parse", r.forward+"^2")
	r.base = r.h.Origin.SHA("main")
	r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, r.base, repo)
	f.SetPlan(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"),
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}},
		map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"review", "test"}})
	r.readHead(t, r.reported, "main")

	transport := &apitest.JoinedContentGitTransport{Dir: r.worktree, Env: r.h.Origin.Environment(), Compared: make(map[[2]string]int)}
	deps := (*api.ServerDepsForTest(f.Served))
	deps.MergeWindowRepos = []string{repo}
	branches := approvalBranchTransport{next: transport, tip: func() string {
		if r.beforeBranchAnswer != nil {
			r.beforeBranchAnswer()
		}
		if r.tip != "" {
			return r.tip
		}
		return r.base
	}, reads: &r.branchReads}
	deps.GitHub = r.h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: branches}))
	deps.ConflictWorker = r.h.Evaluator.Worker
	owner, name, _ := strings.Cut(repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, name)
	if err != nil {
		t.Fatal(err)
	}
	transport.ContentsToken = token
	r.gate = api.NewGateReader(deps, r.h.Evaluator.Worker)
	r.settler = api.NewCheckStatesSettlerForTest(deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	if (*api.CheckStatesSettlerTaskGateForTest(r.settler)) == nil {
		t.Fatal("the settler has no task gate")
	}
	r.publisher = api.NewCheckStatesSettlerForTest(deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	(*api.CheckStatesSettlerTaskGateForTest(r.publisher)) = nil

	// The tester's check set: one ordinary Verification check, which the settler publishes from
	// the results recorded through the results route.
	verification := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md",
		apitest.CheckStatesBlock("proof", apitest.CiCheckOrdinary, "Exercise the delivered work at the pull request head."))
	testserver.AwaitSettled(t, f.Database, verification.Artifact.ID)
	r.prove(t, r.reported)
	r.Settle(t)

	r.owner = f.Worker(t, "session-approval-architect")
	apitest.WantStatus(t, "the daemon names the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []core.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: r.owner.Token}}}), http.StatusOK)
	r.join = f.Take(t, "join", f.Team)
	r.receipt = r.Run(t, r.join, f.Worker(t, "session-approval-joiner"), r.reported, true, "").ID
	r.review = f.Take(t, "review", f.Team)
	r.reviewer = f.Worker(t, "session-approval-reviewer")
	r.reviewBinding = r.launch(t, r.review, r.reviewer, r.reported, true)
	r.reviewReceipt = f.ReportFor(t, r.review, r.reviewBinding, r.reviewer,
		report.Facts{Summary: "Pass", Verdict: "pass", Commit: r.reported, Body: "{}"}).ID
	r.test = f.Take(t, "test", f.Team)
	r.testReceipt = r.Run(t, r.test, f.Worker(t, "session-approval-tester"), r.reported, true, "{}").ID
	r.Settle(t)
	if state, decision := r.reportRow(t, r.testReceipt); state != report.Accepted || decision != "pass" {
		t.Fatalf("before the event, the tester's receipt %s is %s with decision %q; want accepted and pass on proof's pass at %s",
			r.testReceipt, state, decision, r.reported)
	}
	r.accept = f.Take(t, "accept", f.Team)
	r.Run(t, r.accept, r.owner, r.reported, false, "")
	r.Settle(t)
	for _, id := range []string{r.join, r.review, r.test, r.accept} {
		if a := apitest.TaskAttemptIn(t, f.Workflow(t), id); !a.PassStands {
			t.Fatalf("before the event, attempt %s of %s does not stand: %+v", id, a.TaskKey, a)
		}
	}
	return r
}

// approvalBranchTransport answers GitHub's exact branch read of main with the rig's tip (the
// recorded base unless a case moved main past it) and passes every other request on.
type approvalBranchTransport struct {
	next  http.RoundTripper
	tip   func() string
	reads *atomic.Int32
}

func (b approvalBranchTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method != http.MethodGet || !strings.HasSuffix(request.URL.Path, "/repos/"+mergewindowtest.Repo+"/git/ref/heads/main") {
		return b.next.RoundTrip(request)
	}
	b.reads.Add(1)
	answer := httptest.NewRecorder()
	answer.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(answer, `{"ref":"refs/heads/main","object":{"sha":%q,"type":"commit"}}`, b.tip())
	return answer.Result(), nil
}

func (r *approvalCommitRig) git(t *testing.T, args ...string) string {
	t.Helper()
	return r.h.Origin.Git(t, r.worktree, args...)
}

// tree returns tree with path set to content, written through a private index.
func (r *approvalCommitRig) tree(t *testing.T, tree, path, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "blob")
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	blob := r.git(t, "hash-object", "-w", file)
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(t.TempDir(), "index")}
	r.h.Origin.GitWithEnv(t, r.worktree, index, "read-tree", tree)
	r.h.Origin.GitWithEnv(t, r.worktree, index, "update-index", "--add", "--cacheinfo", "100644,"+blob+","+path)
	return r.h.Origin.GitWithEnv(t, r.worktree, index, "write-tree")
}

// readHead stores head as the pull request's head on baseRef. Like the production head writer
// (delivery/pull_request_heads.go), it keeps a replaced head as a former head, so the check set
// published at that head stays a subject of the settler.
func (r *approvalCommitRig) readHead(t *testing.T, head, baseRef string) {
	t.Helper()
	r.h.Exec(`insert into pull_request_former_heads (repo, number, head_sha, event_at)
		select h.repo, h.number, h.head_sha, now() from pull_request_heads h
		where h.repo = $1 and h.number = $2 and h.state = 'open' and h.head_sha <> $3
		on conflict (repo, number, head_sha) do update set event_at = excluded.event_at`, mergewindowtest.Repo, apitest.SettlementPull, head)
	apitest.WriteHeadOnBase(t, r.f.Database, mergewindowtest.Repo, apitest.SettlementPull, head, "open", r.f.Issue.Key, baseRef)
	r.h.Exec(`update pull_request_heads set attribution_complete = true,
		verified_head_repository = repo, verified_repository_head_sha = head_sha, verified_repository_event_at = event_at
		where repo = $1 and number = $2 and issue_key = $3`, mergewindowtest.Repo, apitest.SettlementPull, r.f.Issue.Key)
}

func (r *approvalCommitRig) Settle(t *testing.T) {
	t.Helper()
	settleRounds(t, r.settler, r.f.Issue.Key)
}

// publish runs the settler's rounds with no task gate: it publishes the check states and the
// check scope that the stored rows owe, and it makes no return (returnUncarriedTaskHeads).
func (r *approvalCommitRig) Publish(t *testing.T) {
	t.Helper()
	settleRounds(t, r.publisher, r.f.Issue.Key)
}

func settleRounds(t *testing.T, settler *api.CheckStatesSettlerForTest, issue string) {
	t.Helper()
	for range 8 {
		more, err := api.CheckStatesSettlerSettleRoundForTest(settler, t.Context(), issue)
		if err != nil {
			t.Fatal(err)
		}
		if !more {
			return
		}
	}
}

// run confirms attempt's launch at head, on the pull request when onPull, and reports its pass.
func (r *approvalCommitRig) Run(t *testing.T, attempt string, worker testserver.TourCaller, head string, onPull bool, body string) report.Receipt {
	t.Helper()
	binding := r.launch(t, attempt, worker, head, onPull)
	return r.f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Pass", Verdict: "pass", Commit: head, Body: body})
}

// launch confirms attempt's first launch at head, on the pull request when onPull, and returns its binding.
func (r *approvalCommitRig) launch(t *testing.T, attempt string, worker testserver.TourCaller, head string, onPull bool) string {
	t.Helper()
	binding := uuid.NewString()
	launch := map[string]any{
		"team_run": r.f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
		"repository": mergewindowtest.Repo, "revision": head, "readiness_revision": r.f.LaunchRevision(t, attempt),
	}
	if onPull {
		launch["pull_request"] = apitest.SettlementPull
	}
	apitest.WantStatus(t, "confirm launch 1 at "+head, r.f.Call(t, http.MethodPut,
		"/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, r.f.Daemon, launch), http.StatusOK)
	return binding
}

// prove records a pass of the Verification check proof at head through the results route.
func (r *approvalCommitRig) prove(t *testing.T, head string) {
	t.Helper()
	recorded := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record proof's pass at "+head, testserver.RecordResult(t, r.f.Handler, r.f.Issue.Key,
		apitest.ResultBody("proof", "pass", head, map[string]any{"role": "", "observed": "The delivered work passed at " + head + "."})), http.StatusCreated)).Result
	if recorded.ID == "" || recorded.CommitSHA != head || recorded.Verdict != "pass" {
		t.Fatalf("proof's result at %s is %+v; want a pass at that commit", head, recorded)
	}
}

// retryMarks counts the issue's check-states marks that are due later and count a failure: the
// marks a retry leaves.
func (r *approvalCommitRig) retryMarks(t *testing.T) int64 {
	t.Helper()
	return apitest.CountRows(t, r.f.Database, `select count(*) from check_states_owed where issue_key = $1 and due_at > now() and failures > 0`, r.f.Issue.Key)
}

func (r *approvalCommitRig) reportRow(t *testing.T, receipt string) (state, decision string) {
	t.Helper()
	if err := r.f.Database.Pool.QueryRow(t.Context(), `select state, coalesce(task_decision, '') from workflow_run_reports where id = $1::uuid`,
		receipt).Scan(&state, &decision); err != nil {
		t.Fatal(err)
	}
	return state, decision
}

func (r *approvalCommitRig) Decision(t *testing.T) string {
	t.Helper()
	_, decision := r.reportRow(t, r.receipt)
	return decision
}

func approvalReady(w workflowstore.TaskWorkflow) []string {
	var ready []string
	for _, slot := range w.Tasks {
		if slot.Ready && !slot.Cancelled && slices.Contains([]string{"join", "review", "test", "accept"}, slot.ID) {
			ready = append(ready, slot.ID)
		}
	}
	slices.Sort(ready)
	return ready
}

func approvalAttempts(w workflowstore.TaskWorkflow, task string) []string {
	var ids []string
	for _, a := range w.Attempts {
		if a.Task == task {
			ids = append(ids, a.ID)
		}
	}
	return ids
}

func (r *approvalCommitRig) requireGate(t *testing.T, stage, head string, passed bool, failing ...string) {
	t.Helper()
	result, err := r.gate.ResultsAt(t.Context(), r.f.Issue.Key, head, mergewindowtest.Repo, r.base, apitest.SettlementPull)
	if err != nil || result.AcceptancePassed != passed {
		t.Fatalf("%s: the gate at %s = %+v, %v; want acceptance passed=%t", stage, head, result, err, passed)
	}
	for _, name := range failing {
		if !slices.Contains(result.Failing, name) {
			t.Fatalf("%s: the gate at %s fails %q; want it to name %s", stage, head, result.Failing, name)
		}
	}
	if passed && len(result.Failing) != 0 {
		t.Fatalf("%s: the gate at %s passed with failures %q", stage, head, result.Failing)
	}
}

func (r *approvalCommitRig) requireReturned(t *testing.T, moved string) {
	t.Helper()
	f := r.f
	if got := r.Decision(t); got != "stale" {
		t.Fatalf("join's receipt %s is %q after the head moved to %s; want stale", r.receipt, got, moved)
	}
	w := f.Workflow(t)
	for _, id := range []string{r.join, r.review, r.test, r.accept} {
		if a := apitest.TaskAttemptIn(t, w, id); a.PassStands {
			t.Fatalf("attempt %s of %s still stands at %s", id, a.TaskKey, moved)
		}
	}
	if got := approvalReady(w); !slices.Equal(got, []string{"join"}) {
		t.Fatalf("ready after the return = %q; want join alone", got)
	}
	r.requireGate(t, "after the return, with any GitHub approvals of the new head", moved, false)

	join := f.Take(t, "join", f.Team)
	if join == r.join {
		t.Fatalf("the take after the return gave the old attempt %s", join)
	}
	r.Run(t, join, f.Worker(t, "session-approval-joiner-2"), moved, true, "")
	w = f.Workflow(t)
	if got := approvalReady(w); !slices.Equal(got, []string{"review", "test"}) {
		t.Fatalf("ready after join reported %s = %q; want review and test", moved, got)
	}
	r.requireGate(t, "after join reported the new head", moved, false, "task_check:review", "task_check:test")

	review := f.Take(t, "review", f.Team)
	r.Run(t, review, f.Worker(t, "session-approval-reviewer-2"), moved, true, "{}")
	if got := approvalReady(f.Workflow(t)); !slices.Equal(got, []string{"test"}) {
		t.Fatalf("ready after review passed %s = %q; want test alone", moved, got)
	}
	r.prove(t, moved)
	r.Settle(t)
	test := f.Take(t, "test", f.Team)
	tested := r.Run(t, test, f.Worker(t, "session-approval-tester-2"), moved, true, "{}")
	r.Settle(t)
	if state, decision := r.reportRow(t, tested.ID); state != report.Accepted || decision != "pass" || tested.Commit != moved {
		t.Fatalf("the tester's new receipt %s at %s is %s with decision %q; want accepted and pass at %s", tested.ID, tested.Commit, state, decision, moved)
	}
	if got := approvalReady(f.Workflow(t)); !slices.Equal(got, []string{"accept"}) {
		t.Fatalf("ready after test passed %s = %q; want accept alone", moved, got)
	}
	accept := f.Take(t, "accept", f.Team)
	r.Run(t, accept, r.owner, moved, false, "")
	w = f.Workflow(t)
	for _, rerun := range []struct {
		task, old, id string
		inputs        []string
	}{
		{"join", r.join, join, nil}, {"review", r.review, review, []string{join}}, {"test", r.test, test, []string{join}},
		{"accept", r.accept, accept, []string{review, test}},
	} {
		a := apitest.TaskAttemptIn(t, w, rerun.id)
		launch := a.LatestLaunch()
		attempts := approvalAttempts(w, rerun.task)
		slices.Sort(attempts)
		want := []string{rerun.old, rerun.id}
		slices.Sort(want)
		inputs := true
		for _, input := range rerun.inputs {
			inputs = inputs && slices.ContainsFunc(a.Inputs, func(in workflowstore.AttemptInput) bool { return in.Attempt == input })
		}
		if rerun.id == rerun.old || !a.PassStands || launch == nil || launch.Number != 1 || launch.Placement == nil ||
			launch.Placement.Revision != moved || !slices.Equal(attempts, want) || !inputs {
			t.Fatalf("the rerun of %s = %+v (attempts %q); want one new standing attempt launched once at %s on inputs %q",
				rerun.task, a, attempts, moved, rerun.inputs)
		}
	}
	r.requireGate(t, "after the four reran", moved, true)
}

func (r *approvalCommitRig) requireStanding(t *testing.T, moved string, readGate bool) {
	t.Helper()
	if got := r.Decision(t); got != "pass" {
		t.Fatalf("join's receipt %s is %q after the event; want pass", r.receipt, got)
	}
	if state, decision := r.reportRow(t, r.testReceipt); state != report.Accepted || decision != "pass" {
		t.Fatalf("the tester's receipt %s is %s with decision %q after the event; want accepted and pass", r.testReceipt, state, decision)
	}
	w := r.f.Workflow(t)
	for _, id := range []string{r.join, r.review, r.test, r.accept} {
		if a := apitest.TaskAttemptIn(t, w, id); !a.PassStands {
			t.Fatalf("attempt %s of %s no longer stands after the event", id, a.TaskKey)
		}
	}
	if got := approvalReady(w); len(got) != 0 {
		t.Fatalf("ready after the event = %q; want none", got)
	}
	for task, id := range map[string]string{"join": r.join, "review": r.review, "test": r.test, "accept": r.accept} {
		if got := approvalAttempts(w, task); !slices.Equal(got, []string{id}) {
			t.Fatalf("attempts of %s after the event = %q; want %s alone", task, got, id)
		}
	}
	if readGate {
		r.requireGate(t, "after the event", moved, true)
	}
}
