//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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
// In cases 1, 2 and 3, in case 11 (an own commit, then a merge of main) and in case 12 (a merge of
// another task's head; v-conflict-merge: "In case 4 Dispatch marks the tester's, reviewer's and
// owner's passes stale.") the head is no forward merge alone of the reported commit: join's receipt
// becomes stale, no old pass stands, only join is ready, and the gate refuses; GitHub approvals of
// the new head (case 1) pass nothing. What follows depends on the stale receipt alone, so case 1
// holds it: join runs again once and reports the new head; the gate then names task_check:review and
// task_check:test, in case 12 too; review, test and then accept run again, each once, launched at
// the new head on the new join attempt (test on proof's pass at the new head); and
// the gate then passes. In cases 4, 5, 6, 8 and 9 the receipt stays pass, every pass stands (the
// tester's on its check set at H), no slot is ready and no attempt is added. Case 8 merges a main
// whose change conflicts with the reported commit and resolves it by hand. Case 9b merges a main
// newer than the recorded base_sha: GitHub's branch head is ahead of the record, so nothing is
// decided, the return answers held, and the settler leaves a retry mark for when the record
// catches up.
//
// Red controls (approval-commit dir): rc0 returnUncarriedTaskHeads does nothing (the stale rows
// and case 9b fail); rc0w the settler does not call it (the stale rows fail before the direct
// call, and case 9b finds no retry mark); rc1 an APPROVED
// write-access review at the head keeps the pass (case 1 fails); rc2 a dismissal or a request for
// changes at the head returns the delivery (cases 5 and 6 fail); rc3 a pull request off the
// default branch returns the delivery (case 4 fails); rc4 every moved head counts as ordinary
// (cases 8 and 9 fail); rc5 only a commit with a step trailer counts (no event commit has one,
// so the stale rows fail, and so does every row of TestTheReturnComparesOnlyStoredRowsUnderTheIssueLock); rc6
// every two-parent merge counts as a forward merge of main (cases 11 and 12 fail); rc7 the read
// against a recorded base behind the branch is trusted (case 9b fails); rc9 a held return leaves
// no retry mark (case 9b fails); rc10 a tester's pass stands without its input (the stale rows
// fail); rc13 a pass at another commit stands at the subject commit (SubjectState's atCommit
// dropped), so the gate after join's new report does not name proof (case 1 fails).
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
	type after func(t *testing.T, r *approvalCommitRig, moved string)
	rejoins := func(t *testing.T, r *approvalCommitRig, moved string) { r.requireRejoin(t, moved) }
	reruns := func(t *testing.T, r *approvalCommitRig, moved string) {
		r.requireRerun(t, moved, r.requireRejoin(t, moved))
	}
	for _, c := range []struct {
		name  string
		stale bool
		event event
		after after
	}{
		{"case1_new_commit_then_github_approvals", true, func(t *testing.T, r *approvalCommitRig) string {
			moved := ordinary("The implementer's new commit")(t, r)
			for i, reviewer := range []string{"dispatch-review[bot]", "alice"} {
				r.h.Exec(`insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
					values ($1, $2, $3, $4, 'APPROVED', $5, now(), true)`, mergewindowtest.Repo, apitest.SettlementPull, reviewer, 9001+i, moved)
			}
			return moved
		}, reruns},
		{"case2_force_push_of_the_same_tree", true, func(t *testing.T, r *approvalCommitRig) string {
			same := r.git(t, "commit-tree", r.reported+"^{tree}", "-p", r.base, "-m", "The same tree, force-pushed")
			r.h.Origin.Push(t, r.worktree, same)
			return same
		}, nil},
		{"case3_rebase_on_main", true, func(t *testing.T, r *approvalCommitRig) string {
			tree := r.git(t, "merge-tree", "--write-tree", r.base, r.reported)
			rebased := r.git(t, "commit-tree", tree, "-p", r.base, "-m", "The work, rebased on main")
			r.h.Origin.Push(t, r.worktree, rebased)
			return rebased
		}, nil},
		{"case4_base_branch_change", false, func(t *testing.T, r *approvalCommitRig) string {
			r.readHead(t, r.reported, "release")
			return r.reported
		}, nil},
		{"case5_dismissed_review", false, review("DISMISSED"), nil},
		{"case6_changes_requested", false, review("CHANGES_REQUESTED"), nil},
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
		}, nil},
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
		}, nil},
		{"case9b_merge_of_main_newer_than_recorded_base", false, func(t *testing.T, r *approvalCommitRig) string {
			next := r.h.Origin.Commit(t, r.worktree, r.base, "main moves past the recorded base", map[string]string{"main_next.txt": "next\n"})
			r.tip = next
			tree := r.git(t, "merge-tree", "--write-tree", next, r.reported)
			merge := r.git(t, "commit-tree", tree, "-p", r.reported, "-p", next, "-m", "Merge a main newer than the recorded base")
			r.h.Origin.Push(t, r.worktree, merge)
			return merge
		}, nil},
		{"case11_own_commit_then_merge_of_main", true, func(t *testing.T, r *approvalCommitRig) string {
			own := ordinary("An own commit before a merge of main")(t, r)
			tree := r.git(t, "merge-tree", "--write-tree", r.base, own)
			merge := r.git(t, "commit-tree", tree, "-p", own, "-p", r.base, "-m", "Merge main after an own commit")
			r.h.Origin.Push(t, r.worktree, merge)
			return merge
		}, nil},
		{"case12_merge_of_another_tasks_head", true, func(t *testing.T, r *approvalCommitRig) string {
			other := r.h.Origin.Commit(t, r.worktree, r.base, "Task B's head", map[string]string{"task_b.txt": "B\n"})
			tree := r.git(t, "merge-tree", "--write-tree", r.reported, other)
			merge := r.git(t, "commit-tree", tree, "-p", r.reported, "-p", other, "-m", "Merge task B's head")
			r.h.Origin.Push(t, r.worktree, merge)
			return merge
		}, rejoins},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newApprovalCommitRig(t)
			moved := c.event(t, r)
			if moved != r.reported && c.name != "case4_base_branch_change" {
				r.readHead(t, moved, "main")
			}
			r.Settle(t)
			if c.stale {
				r.requireReturned(t, moved)
				if c.after != nil {
					c.after(t, r, moved)
				}
				return
			}
			unknown := c.name == "case9b_merge_of_main_newer_than_recorded_base"
			if unknown && r.retryMarks(t) == 0 {
				t.Fatalf("the held return at %s left no retry mark for %s", moved, r.f.Issue.Key)
			}
			held, err := delivery.GateReaderReturnUncarriedTaskHeadsForTest((*delivery.CheckStatesSettlerTaskGateForTest(r.settler)), t.Context(), r.f.Issue.Key)
			if err != nil || held != unknown {
				t.Fatalf("the direct return at %s answered held=%t, %v; want held=%t", moved, held, err, unknown)
			}
			r.requireStanding(t, moved, false)
		})
	}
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
	t.Parallel()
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
			t.Parallel()
			r := newApprovalCommitRig(t)
			moved := r.h.Origin.Commit(t, r.worktree, r.reported, "An ordinary commit", map[string]string{"own.txt": "own\n"})
			r.readHead(t, moved, "main")
			gate := (*delivery.CheckStatesSettlerTaskGateForTest(r.settler))
			snapshot, err := api.ServerReadIssueWorkflowForTest(api.GateReaderSForTest(gate), t.Context(), r.f.Issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			producer := delivery.UncarriedTaskProducerForTest(snapshot.TaskWorkflow, mergewindowtest.Repo, apitest.SettlementPull, moved)
			if producer == nil || producer.ID != r.join || producer.Report == nil || producer.Report.ID != r.receipt {
				t.Fatalf("the producer read before the lock is %+v; want join's attempt %s with receipt %s", producer, r.join, r.receipt)
			}
			ordinary, unknown, err := delivery.GateReaderOrdinaryTaskHeadForTest(gate, t.Context(), r.f.Issue.Key, mergewindowtest.Repo, r.base, "main", producer.Report.Commit, moved)
			if err != nil || !ordinary || unknown {
				t.Fatalf("the reads before the lock answered ordinary=%t unknown=%t, %v; want an ordinary head", ordinary, unknown, err)
			}
			if c.change != nil {
				c.change(t, r, moved)
			}
			got, err := delivery.GateReaderReturnTaskHeadForTest(gate, t.Context(), r.f.Issue.Key, mergewindowtest.Repo, apitest.SettlementPull, moved, r.base, "main", producer)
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
	t.Parallel()
	for _, change := range []string{"same_head_correction", "same_head_cancellation"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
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

// TestAMergeOfMainLeavesAManualCheckOpenUntilTheMergerRecordsItsCarry is R41 at the gate and at the
// merger's check hold. The rig's delivery passed at H, the tester on proof's recorded pass at H, and
// its merger is ready. The merger takes its task, launches at H and merges main, so the pull
// request's head moves to F, a merge of main alone (m_apart). Dispatch counts no pass at H for F by
// itself: proof holds no result at F, so the gate carries the acceptance across the merge and fails
// proof. The gate still records the carry of the delivery's receipt to F, which the merger's
// readiness needs, so the merger can launch again (after a handoff or a restart the daemon
// relaunches a task whose launch is ready) while the protected write waits. The merger records the
// carry of proof's pass from H to F through the result-carries route, from the launch that merged
// main or, after the daemon retired that launch, from its launch 2 at F, and the gate then passes
// at F on that stored result. The merge bot reads the gate at each head it judges; the test reads it
// in the bot's place. The gate runs with DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on.
//
// Red control: with the setting off (TestAMergeOfMainReusesTheEarlierPassWhileTheSettingIsOff), the
// gate reuses proof's pass at H for F by itself, so it passes at F before any carry.
func TestAMergeOfMainLeavesAManualCheckOpenUntilTheMergerRecordsItsCarry(t *testing.T) {
	t.Parallel()
	for _, recorder := range []string{"the launch that merged main", "launch 2 at the merge of main"} {
		t.Run(recorder, func(t *testing.T) {
			t.Parallel()
			r := newApprovalCommitRigWith(t, true)
			f := r.f
			attempt, worker, launchReady := r.mergerMergesMain(t)
			if launchReady() {
				t.Fatalf("the merger can launch at the merge of main %s before the gate proved that the delivery carries to it", r.forward)
			}
			before, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, r.forward, mergewindowtest.Repo, r.base, apitest.SettlementPull)
			if err != nil || !before.Read || !before.AcceptancePassed || !slices.Equal(before.Failing, []string{"proof"}) {
				t.Fatalf("the gate at the merge of main %s before any carry = %+v, %v; want the acceptance carried and proof failing, as proof holds no result there",
					r.forward, before, err)
			}
			r.Settle(t)
			if carries, kept := r.sourceCarries(t, r.forward); carries != 1 || kept != 1 {
				t.Fatalf("at the merge of main %s the gate recorded %d carries of the delivery's receipt %s, %d of them kept; want one, kept while proof waits", r.forward, carries, r.receipt, kept)
			}
			if !launchReady() {
				t.Fatalf("the merger cannot launch again at the merge of main %s to record proof's decision", r.forward)
			}
			r.requireStanding(t, r.forward, false)
			if held, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, r.forward, mergewindowtest.Repo, r.base, apitest.SettlementPull); err != nil ||
				!held.Read || !held.AcceptancePassed || !slices.Equal(held.Failing, []string{"proof"}) {
				t.Fatalf("the gate at %s while the merger can launch = %+v, %v; want proof still failing, as no result or carry exists there", r.forward, held, err)
			}
			if stored := apitest.CountRows(t, f.Database, `select count(*) from check_results where commit_sha = $1`, r.forward); stored != 0 {
				t.Fatalf("Dispatch stored %d check results at %s before the merger recorded any", stored, r.forward)
			}
			if recorder == "launch 2 at the merge of main" {
				apitest.WantStatus(t, "the daemon retires the merger's launch 1 at a handoff", f.Call(t, http.MethodDelete,
					"/runs/"+attempt+"/launches/1", f.Daemon, nil), http.StatusOK)
				r.Settle(t)
				if !launchReady() {
					t.Fatalf("the merger cannot launch at the merge of main %s after its launch 1 retired", r.forward)
				}
				worker = f.Worker(t, "session-approval-merger-next")
				r.launchNumber(t, attempt, 2, worker, r.forward, true)
			}
			r.useRangeWorkerForResultWrites()
			r.setRangeBase(t, r.base)

			carried := apitest.WantStatus(t, "the merger records proof's carry", f.Call(t, http.MethodPost, "/result-carries", worker, map[string]any{
				"check": "proof", "commit": r.forward, "carried_from": r.reported,
				"reason": "The merge of main changed no file that proof exercises.",
			}), http.StatusCreated)
			recorded := apitest.DecodeBody[apitest.RecordedResult](t, carried).Result
			if recorded.CommitSHA != r.forward || recorded.Verdict != "pass" || recorded.Session != worker.Token ||
				!strings.Contains(carried.Body.String(), `"carried_from":"`+r.reported+`"`) {
				t.Fatalf("the merger's carry is %+v (%s); want a pass at %s carried from %s by %s", recorded, carried.Body, r.forward, r.reported, worker.Token)
			}
			r.Settle(t)
			r.requireGate(t, "after the merger's carry", r.forward, true)
			if !launchReady() {
				t.Fatalf("the merger cannot launch at %s after proof's carry", r.forward)
			}
		})
	}
}

// TestAMergeOfMainReusesTheEarlierPassWhileTheSettingIsOff is the gate with
// DISPATCH_FORWARD_MERGE_MANUAL_RESULTS off, its default, in the case of
// TestAMergeOfMainLeavesAManualCheckOpenUntilTheMergerRecordsItsCarry: the merger launches at H
// and merges main, so the pull request's head moves to F. The gate reuses proof's pass at H for F
// by itself (carryManualChecks), so it passes at F before any carry, and Dispatch stores no result
// at F. The gate then records the delivery's carry at F and keeps no carry (carry_kept), and the
// merger still cannot launch at F while proof holds no published result there: the merger's hold
// lets it launch at a merge of the base only on a joined approval, which a delivery of one task
// never has, or on a kept carry, which the gate writes only with the setting on.
func TestAMergeOfMainReusesTheEarlierPassWhileTheSettingIsOff(t *testing.T) {
	t.Parallel()
	r := newApprovalCommitRig(t)
	f := r.f
	_, _, launchReady := r.mergerMergesMain(t)
	passed, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, r.forward, mergewindowtest.Repo, r.base, apitest.SettlementPull)
	if err != nil || !passed.Read || !passed.AcceptancePassed || len(passed.Failing) != 0 {
		t.Fatalf("the gate at the merge of main %s before any carry = %+v, %v; want it passed on proof's pass at %s", r.forward, passed, err, r.reported)
	}
	if stored := apitest.CountRows(t, f.Database, `select count(*) from check_results where commit_sha = $1`, r.forward); stored != 0 {
		t.Fatalf("Dispatch stored %d check results at %s; want the pass at %s reused, not copied", stored, r.forward, r.reported)
	}
	r.Settle(t)
	if carries, kept := r.sourceCarries(t, r.forward); carries != 1 || kept != 0 {
		t.Fatalf("at the merge of main %s the gate recorded %d carries of the delivery's receipt %s, %d of them kept; want one, not kept", r.forward, carries, r.receipt, kept)
	}
	if launchReady() {
		t.Fatalf("the merger can launch at the merge of main %s with the setting off; want it held, as proof holds no published result there and no joined approval or kept carry stands", r.forward)
	}
}

// TestAMergeOfMainHoldsTheMergerOnceTheSettingIsOff is the case of
// TestAMergeOfMainLeavesAManualCheckOpenUntilTheMergerRecordsItsCarry with
// DISPATCH_FORWARD_MERGE_MANUAL_RESULTS switched off after the gate kept the carry. The merger
// launches at H and merges main, so the pull request's head moves to F. With the setting on, the
// gate fails proof at F and keeps the carry of the delivery's receipt, so the merger can launch to
// record proof's decision. Then Dispatch runs with the setting off, and the kept carry stays
// stored. The merger must be held as in TestAMergeOfMainReusesTheEarlierPassWhileTheSettingIsOff,
// before and after the gate reuses proof's pass at H for F by itself: with the setting off, a kept
// carry does not let the merger launch, and proof holds no published result at F.
func TestAMergeOfMainHoldsTheMergerOnceTheSettingIsOff(t *testing.T) {
	t.Parallel()
	r := newApprovalCommitRigWith(t, true)
	f := r.f
	_, _, launchReady := r.mergerMergesMain(t)
	if _, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, r.forward, mergewindowtest.Repo, r.base, apitest.SettlementPull); err != nil {
		t.Fatalf("the gate at the merge of main %s with the setting on: %v", r.forward, err)
	}
	r.Settle(t)
	if carries, kept := r.sourceCarries(t, r.forward); carries != 1 || kept != 1 {
		t.Fatalf("with the setting on, at the merge of main %s the gate recorded %d carries of the delivery's receipt %s, %d of them kept; want one, kept while proof waits", r.forward, carries, r.receipt, kept)
	}
	if !launchReady() {
		t.Fatalf("with the setting on, the merger cannot launch at the merge of main %s to record proof's decision", r.forward)
	}

	r.setManualResults(false)
	if launchReady() {
		t.Fatalf("the merger can launch at the merge of main %s once the setting is off, before the gate reads it again; want it held, as with the setting never on: a kept carry counts only while the setting is on", r.forward)
	}
	passed, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, r.forward, mergewindowtest.Repo, r.base, apitest.SettlementPull)
	if err != nil || !passed.Read || !passed.AcceptancePassed || len(passed.Failing) != 0 {
		t.Fatalf("with the setting off, the gate at the merge of main %s = %+v, %v; want it passed on proof's pass at %s, which still stands", r.forward, passed, err, r.reported)
	}
	r.Settle(t)
	if carries, kept := r.sourceCarries(t, r.forward); carries != 1 || kept != 1 {
		t.Fatalf("with the setting off, at %s the store holds %d carries of %s, %d of them kept; want the kept carry still stored, so only the setting decides", r.forward, carries, r.receipt, kept)
	}
	if launchReady() {
		t.Fatalf("the merger can launch at the merge of main %s after the gate passed there with the setting off; want it held, as with the setting never on: proof holds no published result there and no joined approval stands", r.forward)
	}
}

// TestAPlanChangeEndsTheKeptCarryOfAJoinByItsStoredInputs is a plan change while the gate keeps
// the carry of the delivery's receipt at the merge of main F, as proof waits there for its decider
// (R41). A plan change that changes a join's work ends its kept carry, whether or not an approval
// stood behind it, and keeps the kept carry of a delivery of one task. Which of the two a carry is
// comes from its receipt's stored attempt inputs and their stored definitions, as the gate's
// MergeContributors reads them, under the plan before the change and under the new plan, not from a
// walk of the plan: an attests edge from join's attempt to an attempt of other, a task that produces
// work and does not merge separately, makes join a join though no need in the plan names other; an
// input that merged separately by default under the old plan joins when the new plan makes join
// need it, also where the new plan sets other to merge separately, since the stored attempt has no
// such flag; an input whose stored attempt merges separately joins nothing, also where the new plan
// sets other to join; a delivered input joins nothing; and a plan that makes join need other keeps
// the kept carry of the receipt that joined nothing. Each row also reads the stored workflow as the
// gate does after the change, and finds join's attempt a join exactly where the kept carry ends.
func TestAPlanChangeEndsTheKeptCarryOfAJoinByItsStoredInputs(t *testing.T) {
	t.Parallel()
	joinedOther := map[string]any{"id": "other", "role": "implementer", "merges": false}
	otherAloneByDefault := map[string]any{"id": "other", "role": "implementer"}
	otherAlone := map[string]any{"id": "other", "role": "implementer", "merges": true}
	needsOther := apitest.WithFields(apitest.JoinedTask(), map[string]any{"needs": []string{"other"}})
	for _, row := range []struct {
		name             string
		storedInput      bool
		inputDelivered   bool
		other, nextOther map[string]any
		next             []map[string]any
		joined           bool
	}{
		{"a review added to a join by its stored input", true, false, joinedOther, nil, []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("late-review")}, true},
		{"a review added to the stored input alone", true, false, joinedOther, nil, []map[string]any{apitest.JoinedTask(), {"id": "other-review", "role": "reviewer", "attests": []string{"other"}}}, true},
		{"a plan that makes the delivery need its stored input, which merged alone, and adds a review", true, false, otherAloneByDefault, nil,
			[]map[string]any{needsOther, apitest.ReviewOfJoin("late-review")}, true},
		{"a plan that makes the delivery need its stored input, which merged alone by default, sets that input to merge alone, and adds a review", true, false, otherAloneByDefault, otherAlone,
			[]map[string]any{needsOther, apitest.ReviewOfJoin("late-review")}, true},
		{"a review added to a delivery whose stored input merges alone, with that input set to join", true, false, otherAlone, joinedOther,
			[]map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("late-review")}, false},
		{"a review added to a delivery of one task", false, false, joinedOther, nil, []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("late-review")}, false},
		{"a review added to a delivery of one task whose stored input was delivered", true, true, joinedOther, nil, []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("late-review")}, false},
		{"a plan that makes the delivery's task need other", false, false, joinedOther, nil, []map[string]any{needsOther}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			other := row.other
			r := newApprovalCommitRigWith(t, true)
			f := r.f
			plan := func(tasks ...map[string]any) {
				t.Helper()
				f.SetPlan(t, append(slices.Clone(tasks), other, apitest.ReviewOfJoin("review"),
					map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}},
					map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"review", "test"}})...)
			}
			r.mergerMergesMain(t)
			if _, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, r.forward, mergewindowtest.Repo, r.base, apitest.SettlementPull); err != nil {
				t.Fatalf("the gate at the merge of main %s: %v", r.forward, err)
			}
			r.Settle(t)
			if carries, kept := r.sourceCarries(t, r.forward); carries != 1 || kept != 1 {
				t.Fatalf("at the merge of main %s the gate recorded %d carries of the delivery's receipt %s, %d of them kept; want one, kept while proof waits", r.forward, carries, r.receipt, kept)
			}
			plan(apitest.JoinedTask())
			if _, kept := r.sourceCarries(t, r.forward); kept != 1 {
				t.Fatalf("a plan that adds other and changes no task that merges left %d kept carries of %s at %s; want the one kept carry", kept, r.receipt, r.forward)
			}
			if row.storedInput {
				input := f.Take(t, "other", f.Team)
				if row.inputDelivered {
					const otherPull = apitest.SettlementPull + 1
					repo, otherHead := mergewindowtest.Repo, r.git(t, "rev-parse", r.reported+"^")
					f.ServeTaskPullIdentity(repo, otherPull)
					apitest.WriteHead(t, f.Database, repo, otherPull, otherHead, "open", f.Issue.Key)
					apitest.VerifyFixturePullRepository(t, f.Database, repo, otherPull)
					worker, binding := f.Worker(t, "session-approval-other"), uuid.NewString()
					apitest.WantStatus(t, "other launches on its own pull request", f.Call(t, http.MethodPut, "/runs/"+input+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
						TeamRun: f.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding, Repository: repo, PullRequest: otherPull,
						Revision: otherHead, ReadinessRevision: f.LaunchRevision(t, input)}), http.StatusOK)
					f.ReportFor(t, input, binding, worker, report.Facts{Summary: "Finished other", Verdict: "pass", Commit: otherHead, Body: "{}"})
					apitest.WriteKnownMergeOnBase(t, f.Database, repo, otherPull, otherHead, f.Issue.Key, "main", apitest.MergeCommit)
					apitest.VerifyFixturePullRepository(t, f.Database, repo, otherPull)
					if a := apitest.TaskAttemptIn(t, f.Workflow(t), input); !a.Delivered {
						t.Fatalf("other's attempt %s is not delivered after the protected merge of %s#%d: %+v", input, repo, otherPull, a)
					}
				}
				r.h.Exec(`insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests) values ($1, $2::uuid, $3::uuid, true)`,
					f.Issue.Key, r.join, input)
			}
			if row.nextOther != nil {
				other = row.nextOther
			}
			plan(row.next...)
			stored, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			source := stored.Attempt(r.join)
			if source == nil {
				t.Fatalf("%s: the stored workflow has no attempt %s of join", row.name, r.join)
			}
			wantContributors, wantKept := 1, int64(1)
			if row.joined {
				wantContributors, wantKept = 2, 0
			}
			if contributors := stored.MergeContributors(source); len(contributors) != wantContributors {
				t.Errorf("%s: after the plan change the gate reads %d merge contributors of join's attempt %s; want %d", row.name, len(contributors), r.join, wantContributors)
			}
			if _, kept := r.sourceCarries(t, r.forward); kept != wantKept {
				t.Errorf("%s: %d kept carries of %s at %s after the plan change; want %d", row.name, kept, r.receipt, r.forward, wantKept)
			}
		})
	}
}

func (r *approvalCommitRig) sourceCarries(t *testing.T, head string) (int64, int64) {
	t.Helper()
	carries := apitest.CountRows(t, r.f.Database, `select count(*) from workflow_task_carried_heads
		where issue_key = $1 and head_sha = $2 and receipt_id = $3::uuid and not joined_withdrawn`, r.f.Issue.Key, head, r.receipt)
	kept := apitest.CountRows(t, r.f.Database, `select count(*) from workflow_task_carried_heads
		where issue_key = $1 and head_sha = $2 and receipt_id = $3::uuid and carry_kept`, r.f.Issue.Key, head, r.receipt)
	return carries, kept
}

// TestAFailAtAMergeOfMainKeepsTheCheckOutAtTheNextMergeOfMain is a pair of a merge of main (R41)
// and the merge bot's interim waiver of a check with no result (NoBranchNoResult). The merger
// launches at H and merges main to F, where proof holds no result, and proof's run at F fails.
// Main then moves to M and the merger merges M into H: the pull request's head moves to G, and F
// becomes a head that a push replaced. proof holds no result at G either. With
// DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on, the gate fails proof at G and the bot does not waive
// it: the setting ends the waiver of a check that CI does not run. Also with no fail at F, where
// proof's newest result is the pass at H, the bot does not waive proof at G, so no head of a merge
// of main merges before proof's decider records a result or a carry there. Controls: with the
// setting off, the gate reuses the pass at H for G by itself. Where the merger merges M into F
// instead, with the setting off, the gate's reuse walks G's chain back to F and takes F's fail:
// proof fails at G, and the bot does not waive it.
func TestAFailAtAMergeOfMainKeepsTheCheckOutAtTheNextMergeOfMain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                          string
		manualResults, failAtF, ontoF bool
		failing, waived, botReady     bool
	}{
		{name: "a fail at F with the setting on", manualResults: true, failAtF: true, failing: true},
		{name: "no result at F with the setting on", manualResults: true, failing: true},
		{name: "a fail at F with the setting off", failAtF: true, botReady: true},
		{name: "a fail at F with the setting off, and G merges main into F", failAtF: true, ontoF: true, failing: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newApprovalCommitRigWith(t, row.manualResults)
			f := r.f
			r.mergerMergesMain(t)
			if _, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, r.forward, mergewindowtest.Repo, r.base, apitest.SettlementPull); err != nil {
				t.Fatalf("the gate at the merge of main %s: %v", r.forward, err)
			}
			if row.failAtF {
				apitest.WantStatus(t, "record proof's fail at "+r.forward, testserver.RecordResult(t, f.Handler, f.Issue.Key,
					apitest.ResultBody("proof", "fail", r.forward, map[string]any{"role": "", "failed": 1,
						"observed": "The delivered work failed at " + r.forward + "."})), http.StatusCreated)
			}
			r.Settle(t)

			main := r.h.Origin.Commit(t, r.worktree, r.base, "main moves after the first merge of main", map[string]string{"main_next.txt": "next\n"})
			r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, main, mergewindowtest.Repo)
			r.base = main
			onto := r.reported
			if row.ontoF {
				onto = r.forward
			}
			tree := r.git(t, "merge-tree", "--write-tree", r.base, onto)
			next := r.git(t, "commit-tree", tree, "-p", onto, "-p", r.base, "-m", "Merge the new main")
			r.h.Origin.Push(t, r.worktree, next)
			r.readHead(t, next, "main")
			r.Settle(t)

			results, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, next, mergewindowtest.Repo, r.base, apitest.SettlementPull)
			if err != nil || !results.Read || !results.AcceptancePassed || slices.Contains(results.Failing, "proof") != row.failing ||
				slices.Contains(results.NoBranchNoResult, "proof") != row.waived {
				t.Fatalf("the gate at the next merge of main %s = %+v, %v; want the acceptance carried, proof failing=%t and waived=%t",
					next, results, err, row.failing, row.waived)
			}
			if readiness := r.botReadiness(next, results); readiness.Ready != row.botReady ||
				!row.botReady && readiness.Reason != mergebot.LeftOutIssueResultsNotPassed {
				t.Fatalf("the bot at %s reads %+v; want ready=%t, or left out as its issue's results did not pass", next, readiness, row.botReady)
			}
		})
	}
}

// TestAMergeOfMainKeepsThePassesAndHoldsTheMergeForEachManualDecision is v-approval-commit's
// cases 8 and 9 and v-conflict-merge's cases 1 to 3, with DISPATCH_FORWARD_MERGE_MANUAL_RESULTS
// on. The tester's check set is two ordinary Verification checks that CI does not run: proof,
// which the merge cannot reach, and rerun, which it can. join, review, test and accept passed H,
// and join waits at its merge. Main then changes t.txt, the file join changed, so that the two
// conflict, and c.go, a file join leaves alone. Main is merged into H, and each other file of the
// merge is git's merge of the two parents except where the row says:
//
//   - resolved (approval case 8, conflict case 1): t.txt is resolved by hand;
//   - b_go_changed (approval case 9, conflict case 2): b.go, a file with no conflict, changes too;
//   - c_go_left_out (conflict case 3): main's change to c.go is left out;
//   - implementer_merged: the implementer, not the merger, makes the resolved merge, and the
//     tester decides (v-rerun-checks-candidate's second path).
//
// In each row the planned attestations and the acceptance stand: join's receipt stays pass, no
// task of join, review, test or accept is ready, and none gets a new attempt, so no new planned
// review or acceptance is required, and the merge is not compared with git's merge of its
// parents. Dispatch stores no result at the merge and counts no earlier pass there by itself, so
// the gate fails proof and rerun and the merge bot leaves the pull request out, while the merger's
// task can launch at the merge. Dispatch refuses a carry across each resolved merge. The decider
// runs proof with its negative control and records the pass, while the gate still fails rerun.
// The decider then runs rerun with its negative control. After that pass the gate and bot are ready.
// The pull request then merges at that head, and Dispatch records join's work as delivered.
//
// Negative controls: the gate counting an earlier pass at a merge of main by itself (the setting
// off, carryManualChecks) passes the gate at the merge before any decision, the premature
// readiness each row refuses; the conflict worker taking no merge as adding main's ancestry
// (addsBaseAncestry's answer dropped) ends the passes in every row (join's receipt goes stale);
// the gate not admitting the merger at a merge that waits for manual results
// (awaitsManualResults) leaves the merger rows no task to decide in, and the implementer row
// no merger.
func TestAMergeOfMainKeepsThePassesAndHoldsTheMergeForEachManualDecision(t *testing.T) {
	t.Parallel()
	const mainGo = "package c\n\nconst Main = true\n"
	for _, row := range []struct {
		name                         string
		changeB, leaveC, implementer bool
		differs                      []string
	}{
		{name: "resolved", differs: []string{"t.txt"}},
		{name: "b_go_changed", changeB: true, differs: []string{"b.go", "t.txt"}},
		{name: "c_go_left_out", leaveC: true, differs: []string{"c.go", "t.txt"}},
		{name: "implementer_merged", implementer: true, differs: []string{"t.txt"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newApprovalCommitRigOf(t, true, approvalBranch, "proof", "rerun")
			f := r.f
			if changed := strings.Fields(r.git(t, "diff", "--name-only", r.base+"..."+r.reported)); !slices.Equal(changed, []string{"t.txt"}) {
				t.Fatalf("the reported commit %s changes %q against main %s; want t.txt alone", r.reported, changed, r.base)
			}
			decider := f.Worker(t, "session-approval-tester-decides")
			var launchReady func() bool
			if !row.implementer {
				_, decider, launchReady = r.mergerLaunchesAtTheReportedHead(t)
			}

			main := r.h.Origin.Commit(t, r.worktree, r.base, "main changes t.txt and c.go", map[string]string{"t.txt": "main's version\n", "c.go": mainGo})
			r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, main, mergewindowtest.Repo)
			r.base = main
			tree := r.tree(t, r.reported+"^{tree}", "t.txt", "resolved by hand\n")
			if !row.leaveC {
				tree = r.tree(t, tree, "c.go", mainGo)
			}
			if row.changeB {
				tree = r.tree(t, tree, "b.go", "package b\n\nconst Changed = true\n")
			}
			merge := r.git(t, "commit-tree", tree, "-p", r.reported, "-p", main, "-m", "Merge main, resolving t.txt")
			if differs := strings.Fields(r.git(t, "diff", "--name-only", main, merge)); !slices.Equal(differs, row.differs) {
				t.Fatalf("the merge %s differs from main %s in %q; want %q", merge, main, differs, row.differs)
			}
			r.h.Origin.Push(t, r.worktree, merge)
			r.readHead(t, merge, "main")
			r.Settle(t)

			r.requireStanding(t, merge, false)
			r.requireDecisions(t, "before any decision at the merge", merge, "proof", "rerun")
			if stored := apitest.CountRows(t, f.Database, `select count(*) from check_results where commit_sha = $1`, merge); stored != 0 {
				t.Fatalf("Dispatch stored %d check results at the merge %s before its decider recorded any", stored, merge)
			}
			if row.implementer {
				if merger := r.mergerSlot(t); !merger.Ready {
					t.Fatalf("the merger cannot take its task at the implementer's merge %s: %+v", merge, merger)
				}
			} else if !launchReady() {
				t.Fatalf("the merger cannot launch at its merge %s to decide", merge)
			}
			r.useRangeWorkerForResultWrites()
			r.setRangeBase(t, main)

			r.refuseRangeCarry(t, decider, r.reported, merge)
			r.requireDecisions(t, "after refusing proof's carry", merge, "proof", "rerun")
			proof := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "the decider records proof's fresh pass", f.Call(t, http.MethodPost, "/results", decider,
				apitest.ResultBody("proof", "pass", merge, map[string]any{"observed": "Proof passed at the merge " + merge + ".",
					"negative_control": "Changed an input to proof at the merge, and proof failed."})), http.StatusCreated)).Result
			if proof.CommitSHA != merge || proof.Verdict != "pass" || proof.CarriedFrom != nil || proof.Session != decider.Token || proof.NegativeControl == "" {
				t.Fatalf("proof's result is %+v; want a fresh pass at %s with its negative control, by %s", proof, merge, decider.Token)
			}
			r.Settle(t)
			r.requireDecisions(t, "with rerun's result withheld", merge, "rerun")

			rerun := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "the decider records rerun's pass at the merge", f.Call(t, http.MethodPost, "/results", decider,
				apitest.ResultBody("rerun", "pass", merge, map[string]any{"observed": "rerun passed at the merge " + merge + ".",
					"negative_control": "Restored main's t.txt in the merge, and rerun failed."})), http.StatusCreated)).Result
			if rerun.CommitSHA != merge || rerun.Verdict != "pass" || rerun.Session != decider.Token || rerun.NegativeControl == "" {
				t.Fatalf("rerun's result is %+v; want a pass at %s with its negative control, by %s", rerun, merge, decider.Token)
			}
			r.Settle(t)
			r.requireDecisions(t, "after both decisions", merge)
			r.requireStanding(t, merge, false)

			squash := r.git(t, "commit-tree", merge+"^{tree}", "-p", main, "-m", "Squash the pull request")
			r.h.Origin.Push(t, r.worktree, squash)
			apitest.WriteKnownMergeOnBase(t, f.Database, mergewindowtest.Repo, apitest.SettlementPull, merge, f.Issue.Key, "main", squash)
			apitest.VerifyFixturePullRepository(t, f.Database, mergewindowtest.Repo, apitest.SettlementPull)
			r.Settle(t)
			if join := apitest.TaskAttemptIn(t, f.Workflow(t), r.join); !join.Delivered {
				t.Fatalf("the merge of the pull request at %s did not deliver join's work: %+v", merge, join)
			}
		})
	}
}

// requireDecisions requires the gate at head to carry the acceptance and to fail exactly the
// checks named, and the merge bot to be ready only when it fails none.
func (r *approvalCommitRig) requireDecisions(t *testing.T, stage, head string, failing ...string) {
	t.Helper()
	results, err := r.gate.ResultsAt(t.Context(), r.f.Issue.Key, head, mergewindowtest.Repo, r.base, apitest.SettlementPull)
	if err != nil || !results.Read || !results.AcceptancePassed || !slices.Equal(slices.Sorted(slices.Values(results.Failing)), failing) {
		t.Fatalf("%s: the gate at %s = %+v, %v; want the acceptance carried and failing %q", stage, head, results, err, failing)
	}
	if readiness := r.botReadiness(head, results); readiness.Ready != (len(failing) == 0) ||
		len(failing) != 0 && readiness.Reason != mergebot.LeftOutIssueResultsNotPassed {
		t.Fatalf("%s: the bot at %s reads %+v; want ready=%t, or left out as its issue's results did not pass", stage, head, readiness, len(failing) == 0)
	}
}

// TestEachMergeOfMainKeepsThePlannedPassesAndWaitsForEachManualDecision is v-merge-ordinary case
// 5 with DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on. After the planned review, test and acceptance
// passed at H, main moves and one of four merges of main becomes the pull request's head M: a
// clean merge, a conflict resolved with the reported behaviour intact, a conflict resolution that
// changes behaviour and a file the manual check proof reads, and a clean merge with an extra tree
// edit in the merge commit. In each, Dispatch classes M as a merge of main: join's receipt stays
// pass, review, test and accept keep their one attempt and their pass, and no planned task runs
// again. Dispatch still counts no pass of proof at M while proof's decision is withheld: the gate
// fails proof there and the merge bot leaves the pull request out. proof names the pull request's
// branch, so the merge bot's interim waiver of a check that names no branch and holds no result
// does not apply. The decider carries the earlier pass after the clean merge and runs proof with
// its negative control after each other merge. The gate then passes at M with the planned passes
// it kept, and the bot readies M only while the repository's own checks pass there too.
//
// Red controls: with the gate reading the setting as off (manualResults := false in
// resultsOfChecks), proof's pass at H counts at M before any decision, so every row fails at the
// withheld decision; with every moved head read as ordinary (ordinaryTaskHead answers ordinary
// whatever the conflict worker proves), join's receipt goes stale and every row fails at the kept
// planned passes.
func TestEachMergeOfMainKeepsThePlannedPassesAndWaitsForEachManualDecision(t *testing.T) {
	t.Parallel()
	mainMoves := func(t *testing.T, r *approvalCommitRig, files map[string]string) {
		t.Helper()
		main := r.h.Origin.Commit(t, r.worktree, r.base, "main moves before the merge", files)
		r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, main, mergewindowtest.Repo)
		r.base = main
	}
	reportedFile := func(t *testing.T, r *approvalCommitRig) string {
		t.Helper()
		changed := strings.Fields(r.git(t, "diff", "--name-only", r.base+"..."+r.reported))
		if len(changed) == 0 {
			t.Fatalf("UNKNOWN: the reported commit %s changes no file against main %s", r.reported, r.base)
		}
		return changed[0]
	}
	merge := func(t *testing.T, r *approvalCommitRig, tree, message string) string {
		t.Helper()
		commit := r.git(t, "commit-tree", tree, "-p", r.reported, "-p", r.base, "-m", message)
		r.h.Origin.Push(t, r.worktree, commit)
		return commit
	}
	for _, row := range []struct {
		name string
		// rerun runs proof again at the merge; otherwise its decider carries the pass at H.
		rerun bool
		event func(t *testing.T, r *approvalCommitRig) string
	}{
		{name: "clean merge", event: func(t *testing.T, r *approvalCommitRig) string {
			mainMoves(t, r, map[string]string{"main_moved.txt": "moved\n"})
			return merge(t, r, r.git(t, "merge-tree", "--write-tree", r.base, r.reported), "Merge main")
		}},
		{name: "conflict resolved with the reported behaviour intact", rerun: true, event: func(t *testing.T, r *approvalCommitRig) string {
			file := reportedFile(t, r)
			mainMoves(t, r, map[string]string{file: "main's version\n"})
			return merge(t, r, r.git(t, "rev-parse", r.reported+"^{tree}"), "Merge main, keeping the work's "+file)
		}},
		{name: "conflict resolution that changes behaviour and a check input", rerun: true, event: func(t *testing.T, r *approvalCommitRig) string {
			file := reportedFile(t, r)
			mainMoves(t, r, map[string]string{file: "main's version\n"})
			return merge(t, r, r.tree(t, r.reported+"^{tree}", file, "both versions, combined by hand\n"), "Merge main, combining "+file)
		}},
		{name: "clean merge with an extra edit in the merge commit", rerun: true, event: func(t *testing.T, r *approvalCommitRig) string {
			mainMoves(t, r, map[string]string{"main_moved.txt": "moved\n"})
			tree := r.tree(t, r.git(t, "merge-tree", "--write-tree", r.base, r.reported), "b.go", "package b\n\nconst Changed = true\n")
			return merge(t, r, tree, "Merge main, and change b.go")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newApprovalCommitRigOf(t, true, approvalBranch, "proof")
			f := r.f
			moved := row.event(t, r)
			r.readHead(t, moved, "main")
			r.Settle(t)
			r.requireStanding(t, moved, false)

			withheld, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, moved, mergewindowtest.Repo, r.base, apitest.SettlementPull)
			if err != nil || !withheld.Read || !withheld.AcceptancePassed || !slices.Equal(withheld.Failing, []string{"proof"}) ||
				len(withheld.NoBranchNoResult) != 0 {
				t.Fatalf("the gate at the merge of main %s while proof's decision is withheld = %+v, %v; want the planned passes kept and proof failing, not waived",
					moved, withheld, err)
			}
			if readiness := r.botReadiness(moved, withheld); readiness.Ready || readiness.Reason != mergebot.LeftOutIssueResultsNotPassed {
				t.Fatalf("the bot at %s while proof's decision is withheld reads %+v; want it left out as its issue's results did not pass", moved, readiness)
			}
			if stored := apitest.CountRows(t, f.Database, `select count(*) from check_results where commit_sha = $1`, moved); stored != 0 {
				t.Fatalf("Dispatch stored %d check results at %s before proof's decider recorded one", stored, moved)
			}

			decider := f.Worker(t, "session-forward-merge-decider")
			r.useRangeWorkerForResultWrites()
			r.setRangeBase(t, r.base)
			if row.rerun {
				r.refuseRangeCarry(t, decider, r.reported, moved)
				recorded := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "run proof again at "+moved, f.Call(t, http.MethodPost, "/results", decider,
					apitest.ResultBody("proof", "pass", moved, map[string]any{"observed": "The merged work passed at " + moved + ".",
						"negative_control": "Changed an input to proof at the merge, and proof failed."})), http.StatusCreated)).Result
				if recorded.CommitSHA != moved || recorded.Verdict != "pass" || recorded.CarriedFrom != nil ||
					recorded.Session != decider.Token || recorded.NegativeControl == "" {
					t.Fatalf("proof's new run is %+v; want a pass at %s", recorded, moved)
				}
			} else {
				carried := apitest.WantStatus(t, "the decider carries proof's pass", f.Call(t, http.MethodPost, "/result-carries", decider, map[string]any{
					"check": "proof", "commit": moved, "carried_from": r.reported,
					"reason": "The merge of main changed no file that proof exercises.",
				}), http.StatusCreated)
				if recorded := apitest.DecodeBody[apitest.RecordedResult](t, carried).Result; recorded.CommitSHA != moved || recorded.Verdict != "pass" ||
					!strings.Contains(carried.Body.String(), `"carried_from":"`+r.reported+`"`) {
					t.Fatalf("proof's carry is %+v (%s); want a pass at %s carried from %s", recorded, carried.Body, moved, r.reported)
				}
			}
			r.Settle(t)
			r.requireStanding(t, moved, true)
			decided, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, moved, mergewindowtest.Repo, r.base, apitest.SettlementPull)
			if err != nil {
				t.Fatal(err)
			}
			if readiness := r.botReadinessWith(moved, decided, nil); !readiness.Ready {
				t.Fatalf("the bot at %s after proof's decision, with the repository's required check passed, reads %+v; want it ready", moved, readiness)
			}
			if readiness := r.botReadinessWith(moved, decided, func(pull *mergewindow.PullRequest) {
				pull.GitHubReadiness.HeadChecks.Contexts[0].Conclusion = "FAILURE"
			}); readiness.Ready || readiness.Reason != mergebot.LeftOutCIOKNotPassed {
				t.Fatalf("the bot at %s with the repository's required check not passed reads %+v; want it left out for that check", moved, readiness)
			}
		})
	}
}

func TestManualResultSourcesAcrossDestinationMerges(t *testing.T) {
	t.Parallel()
	const repo = mergewindowtest.Repo
	const pull = apitest.SettlementPull
	const input = "range-input.txt"
	const destinationFile = "destination-only.txt"

	for _, row := range []struct {
		name, branch    string
		conflict, extra bool
		wrong, unknown  bool
	}{
		{name: "clean_main", branch: "main"},
		{name: "resolved_conflict", branch: "main", conflict: true},
		{name: "extra_edit", branch: "main", extra: true},
		{name: "release_destination", branch: "release"},
		{name: "wrong_destination", branch: "release", wrong: true},
		{name: "unknown_destination", branch: "main", unknown: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newApprovalCommitRigOf(t, true, approvalBranch, "proof")
			r.useRangeWorkerForResultWrites()
			f, a := r.f, r.reported
			if row.branch == "release" {
				r.release = r.base
			}
			b := r.h.Origin.Commit(t, r.worktree, a, "Ordinary work after A", map[string]string{input: "ordinary work at B\n"})
			r.readHead(t, b, "main")
			if !t.Run("fresh_evidence_at_b", func(t *testing.T) {
				r.Settle(t)
				r.requireReturned(t, b)
				r.requireRerun(t, b, r.requireRejoin(t, b))
			}) {
				return
			}
			before, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			bReceipt := before.TaskResultAttempt(before.Slot(apitest.TaskSlotIn(t, *before, "join").Key)).Report.ID

			destinationFiles := map[string]string{destinationFile: "ordinary destination commit\n"}
			if row.conflict {
				destinationFiles[input] = "destination's competing change\n"
			}
			destination := r.advanceRangeDestination(t, row.branch, destinationFiles)
			secondParent := destination
			if row.wrong {
				secondParent = r.advanceRangeDestination(t, "main", map[string]string{"main-only.txt": "other branch\n"})
			}
			var tree string
			if row.conflict {
				tree = r.tree(t, b+"^{tree}", destinationFile, destinationFiles[destinationFile])
				tree = r.tree(t, tree, input, "the two changes resolved together\n")
			} else {
				tree = r.git(t, "merge-tree", "--write-tree", b, secondParent)
				if row.extra {
					tree = r.tree(t, tree, input, "extra edit made in the merge\n")
				}
			}
			c := r.pushRangeMerge(t, b, secondParent, tree)
			r.readHead(t, c, row.branch)
			fromA, fromB := conflicts.ForwardMergePair{From: a, To: c}, conflicts.ForwardMergePair{From: b, To: c}
			tester := f.Worker(t, "session-range-tester")
			r.nameRangeTester(t, tester)
			if row.unknown {
				unknown := r.rangeAnswers(t, apitest.StrayCommit, fromA, fromB)
				for _, answer := range unknown {
					if answer.Error == "" || answer.BaseMergesOnly || answer.ForwardMergeOnly || answer.ConflictMerges != nil {
						t.Fatalf("missing destination object for %s..%s gave %+v, want an unanswered range", answer.Pair.From, c, answer)
					}
				}
				got, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, c, repo, apitest.StrayCommit, pull)
				if err == nil || got.Read || got.AcceptancePassed {
					t.Fatalf("gate counted acceptance before the destination could be read: %+v, err=%v", got, err)
				}
				if _, decision := r.reportRow(t, bReceipt); decision != "pass" {
					t.Fatalf("an unread destination changed the producer's stored decision to %q, want pass", decision)
				}
				r.setRangeBase(t, apitest.StrayCommit)
				t.Run("refuse_unreadable_range", func(t *testing.T) {
					r.refuseRangeCarry(t, tester, b, c)
				})
				r.setRangeBase(t, destination)
				r.requireRangeResultCount(t, c, 0)
			}

			answers := r.rangeAnswers(t, destination, fromA, fromB)
			var changedMerge []string
			if row.conflict || row.extra {
				changedMerge = []string{c}
			}
			requireRangeAnswer(t, answers[0], false, false, changedMerge)
			requireRangeAnswer(t, answers[1], !row.wrong, !row.wrong && len(changedMerge) == 0, changedMerge)
			r.setRangeBase(t, destination)
			t.Run("refuse_carry_across_ordinary_commit", func(t *testing.T) {
				r.refuseRangeCarry(t, tester, a, c)
			})
			r.requireRangeResultCount(t, c, 0)
			if row.wrong {
				t.Run("refuse_carry_from_wrong_destination", func(t *testing.T) {
					r.refuseRangeCarry(t, tester, b, c)
				})
				got, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, c, repo, destination, pull)
				if err != nil || !got.Read || got.AcceptancePassed ||
					!slices.Contains(got.Failing, workflowstore.MissingDeliveryHead) {
					t.Fatalf("gate at %s after merging main into a release pull = %+v, err=%v, want the delivery head refused", c, got, err)
				}
				r.Settle(t)
				if _, decision := r.reportRow(t, bReceipt); decision != "stale" {
					t.Fatalf("merging the wrong destination left the producer's stored decision %q, want stale", decision)
				}
				r.requireRangeResultCount(t, c, 0)
				return
			}

			r.Settle(t)
			withheld, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, c, repo, destination, pull)
			if err != nil || !withheld.Read || !withheld.AcceptancePassed ||
				!slices.Equal(withheld.Failing, []string{"proof"}) || len(withheld.NoBranchNoResult) != 0 {
				t.Fatalf("gate at %s with the planned evidence from B=%s and results at A and B = %+v, err=%v; want standing acceptance and only proof missing at C",
					c, b, withheld, err)
			}
			if len(changedMerge) == 0 {
				r.carryRangeProof(t, tester, b, c, "The destination merge left proof's input from B unchanged.")
			} else {
				if !t.Run("refuse_carry_across_changed_merge", func(t *testing.T) {
					const reason = "The earlier proof still applies after merging the destination."
					t.Run("record", func(t *testing.T) {
						response := r.sendRangeCarry(t, tester, "", b, c, reason)
						apitest.RequireRefused(t, response, http.StatusConflict, "CARRY_RANGE_NOT_CONFIRMED")
					})
					t.Run("dry_run", func(t *testing.T) {
						response := r.sendRangeCarry(t, tester, "/dry-run", b, c, reason)
						apitest.RequireRefused(t, response, http.StatusConflict, "CARRY_RANGE_NOT_CONFIRMED")
					})
					r.requireRangeResultCount(t, c, 0)
					r.requireDecisions(t, "after refusing the carry", c, "proof")
				}) {
					return
				}
				r.recordRangeProof(t, tester, c, "Restored the pre-merge input and proof failed.")
			}
			r.Settle(t)
			after := f.Workflow(t)
			for _, task := range []string{"join", "review", "test", "accept"} {
				want := before.TaskResultAttempt(before.Slot(apitest.TaskSlotIn(t, *before, task).Key))
				if want == nil || want.Report == nil || want.Report.Commit != b {
					t.Fatalf("%s had no selected report at B=%s before the merge: %+v", task, b, want)
				}
				got := apitest.TaskAttemptIn(t, after, want.ID)
				if !got.PassStands || got.Report == nil || got.Report.ID != want.Report.ID || got.Report.Commit != b ||
					!slices.Equal(approvalAttempts(after, task), approvalAttempts(*before, task)) {
					t.Fatalf("%s at %s no longer uses the same report from B=%s: %+v", task, c, b, got)
				}
			}
			decided, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, c, repo, destination, pull)
			if err != nil || !decided.Read || !decided.AcceptancePassed || len(decided.Failing) != 0 {
				t.Fatalf("gate at %s after the tester's decision = %+v, err=%v, want acceptance from B and no failures", c, decided, err)
			}
			r.requireRangeResultCount(t, c, 1)
		})
	}

	t.Run("rewritten_source_omitted", func(t *testing.T) {
		t.Parallel()
		r := newApprovalCommitRigOf(t, true, approvalBranch, "proof")
		r.useRangeWorkerForResultWrites()
		a, firstParent := r.reported, r.base
		firstBase := r.advanceRangeDestination(t, "main", map[string]string{"first-destination.txt": "one\n"})
		first := r.pushRangeMerge(t, firstParent, firstBase, firstBase+"^{tree}")
		lastBase := r.advanceRangeDestination(t, "main", map[string]string{"second-destination.txt": "two\n"})
		c := r.pushRangeMerge(t, first, lastBase, lastBase+"^{tree}")
		if common := r.git(t, "merge-base", a, c); common == a {
			t.Fatalf("the rewritten head %s still contains A=%s", c, a)
		}
		if got := strings.Fields(r.git(t, "rev-list", a+".."+c, "^"+lastBase)); !slices.Equal(got, []string{c, first}) {
			t.Fatalf("rewritten range outside the destination contains %v, want only the two destination merges", got)
		}
		r.readHead(t, c, "main")
		r.setRangeBase(t, lastBase)
		tester := r.f.Worker(t, "session-rewritten-range-tester")
		r.nameRangeTester(t, tester)
		t.Run("refuse_carry_without_source_ancestry", func(t *testing.T) {
			r.refuseRangeCarry(t, tester, a, c)
		})
		answer := r.rangeAnswers(t, lastBase, conflicts.ForwardMergePair{From: a, To: c})[0]
		requireRangeAnswer(t, answer, false, false, nil)
		r.requireGate(t, "replacement omits the old report's source", c, false, workflowstore.MissingDeliveryHead)
		r.requireRangeResultCount(t, c, 0)
		r.Settle(t)
		r.requireReturned(t, c)
		r.requireRerun(t, c, r.requireRejoin(t, c))
		r.requireRangeResultCount(t, c, 1)
	})

	t.Run("two_earlier_sources_with_distinct_reasons", func(t *testing.T) {
		t.Parallel()
		r := newApprovalCommitRigOf(t, true, approvalBranch, "proof")
		r.useRangeWorkerForResultWrites()
		a := r.reported
		firstBase := r.advanceRangeDestination(t, "main", map[string]string{"first-destination.txt": "one\n"})
		b := r.pushRangeMerge(t, a, firstBase, r.git(t, "merge-tree", "--write-tree", a, firstBase))
		r.readHead(t, b, "main")
		tester := r.f.Worker(t, "session-two-sources-tester")
		r.nameRangeTester(t, tester)
		r.recordRangeProof(t, tester, b, "Changed the work exercised by proof at B and proof failed.")
		r.Settle(t)
		r.requireGate(t, "the tester recorded a pass at B", b, true)

		lastBase := r.advanceRangeDestination(t, "main", map[string]string{"second-destination.txt": "two\n"})
		c := r.pushRangeMerge(t, b, lastBase, r.git(t, "merge-tree", "--write-tree", b, lastBase))
		r.readHead(t, c, "main")
		r.setRangeBase(t, lastBase)
		for _, answer := range r.rangeAnswers(t, lastBase, conflicts.ForwardMergePair{From: a, To: c}, conflicts.ForwardMergePair{From: b, To: c}) {
			requireRangeAnswer(t, answer, true, true, nil)
		}
		r.Settle(t)
		r.requireDecisions(t, "before the tester records either carry", c, "proof")
		r.requireRangeResultCount(t, c, 0)
		fromA := r.carryRangeProof(t, tester, a, c, "Neither destination merge changed the work that passed at A.")
		fromB := r.carryRangeProof(t, tester, b, c, "The second destination merge left the work checked at B intact.")
		if fromA == fromB {
			t.Fatalf("both source decisions returned the same result ID %s", fromA)
		}
		r.requireRangeResultCount(t, c, 2)
		r.Settle(t)
		r.requireDecisions(t, "after the two carries", c)
		r.requireStanding(t, c, false)
	})
}

func (r *approvalCommitRig) useRangeWorkerForResultWrites() {
	deps := api.ServerDepsForTest(r.f.Served)
	deps.GitHub = r.deps.GitHub
	deps.ConflictWorker = r.deps.ConflictWorker
}

func (r *approvalCommitRig) setRangeBase(t *testing.T, base string) {
	t.Helper()
	r.h.Exec(`update pull_request_heads
		set base_sha = $3, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
		where repo = $1 and number = $2`, mergewindowtest.Repo, apitest.SettlementPull, base)
}

func (r *approvalCommitRig) advanceRangeDestination(t *testing.T, branch string, files map[string]string) string {
	t.Helper()
	parent := r.base
	if branch == "release" {
		parent = r.release
	}
	next := r.h.Origin.Commit(t, r.worktree, parent, "Advance "+branch, files)
	if branch == "release" {
		r.release = next
	} else {
		r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, next, mergewindowtest.Repo)
		r.base = next
	}
	return next
}

func (r *approvalCommitRig) pushRangeMerge(t *testing.T, first, second, tree string) string {
	t.Helper()
	merge := r.git(t, "commit-tree", tree, "-p", first, "-p", second, "-m", "Merge the destination")
	r.h.Origin.Push(t, r.worktree, merge)
	return merge
}

func (r *approvalCommitRig) rangeAnswers(t *testing.T, base string, pairs ...conflicts.ForwardMergePair) []conflicts.ForwardMergeAnswer {
	t.Helper()
	repo := mergewindowtest.Repo
	owner, name, _ := strings.Cut(repo, "/")
	token, _, err := r.deps.GitHub.RepositoryContentsToken(t.Context(), owner, name)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := r.h.Evaluator.Worker.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{
		Repo: repo, FetchToken: token, Base: base, Pairs: pairs,
	})
	if err != nil || len(answer.Answers) != len(pairs) {
		t.Fatalf("forward merge ranges %v against %s = %+v, err=%v", pairs, base, answer, err)
	}
	for i, got := range answer.Answers {
		if got.Pair != pairs[i] {
			t.Fatalf("worker answered pair %+v, want %+v", got.Pair, pairs[i])
		}
	}
	return answer.Answers
}

func requireRangeAnswer(t *testing.T, answer conflicts.ForwardMergeAnswer, baseOnly, clean bool, changed []string) {
	t.Helper()
	if answer.Error != "" || !answer.DecidesBaseMergesOnly() || answer.BaseMergesOnly != baseOnly ||
		answer.ForwardMergeOnly != clean || !slices.Equal(answer.ConflictMerges, changed) {
		t.Fatalf("range %s..%s = %+v; want base merges only=%t clean=%t changed merges=%v",
			answer.Pair.From, answer.Pair.To, answer, baseOnly, clean, changed)
	}
}

func (r *approvalCommitRig) nameRangeTester(t *testing.T, tester testserver.TourCaller) {
	t.Helper()
	apitest.WantStatus(t, "name the architect and the assigned tester", r.f.Call(t, http.MethodPut, "/role-holder-session-set", r.f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{
			{Role: "architect", Session: r.owner.Token},
			{Role: "tester", Session: tester.Token},
		}}), http.StatusOK)
}

func (r *approvalCommitRig) recordRangeProof(t *testing.T, tester testserver.TourCaller, head, control string) {
	t.Helper()
	response := r.f.Call(t, http.MethodPost, "/results", tester, apitest.ResultBody("proof", "pass", head, map[string]any{
		"actor":    map[string]string{"kind": "session", "id": tester.Token},
		"observed": "Proof passed at " + head, "negative_control": control,
	}))
	got := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the tester's fresh pass", response, http.StatusCreated)).Result
	if got.ID == "" || got.CommitSHA != head || got.Verdict != "pass" || got.CarriedFrom != nil ||
		got.NegativeControl != control || got.Session != tester.Token || got.Role != "tester" {
		t.Fatalf("fresh result at %s = %+v; want the tester's new pass and its negative control", head, got)
	}
}

func (r *approvalCommitRig) carryRangeProof(t *testing.T, tester testserver.TourCaller, from, head, reason string) string {
	t.Helper()
	response := r.sendRangeCarry(t, tester, "", from, head, reason)
	got := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the tester's carry", response, http.StatusCreated)).Result
	if got.ID == "" || got.CommitSHA != head || got.Verdict != "pass" || got.CarriedFrom == nil || *got.CarriedFrom != from ||
		got.Session != tester.Token || got.Role != "tester" || got.NegativeControl == "" {
		t.Fatalf("carry from %s to %s = %+v; want the tester's explicit carry with its source and negative control", from, head, got)
	}
	stored := apitest.CountRows(t, r.f.Database, `select count(*) from check_results
		where id = $1::uuid and issue_key = $2 and check_block_id = 'proof' and commit_sha = $3
		  and verdict = 'pass' and carried_from = $4 and observed = $5 and session = $6 and role = 'tester'`,
		got.ID, r.f.Issue.Key, head, from, "carried from "+from+": "+reason, tester.Token)
	if stored != 1 {
		t.Fatalf("carry %s from %s to %s did not persist its source and reason %q", got.ID, from, head, reason)
	}
	return got.ID
}

func (r *approvalCommitRig) sendRangeCarry(t *testing.T, tester testserver.TourCaller, suffix, from, head, reason string) *httptest.ResponseRecorder {
	t.Helper()
	return r.f.Call(t, http.MethodPost, "/result-carries"+suffix, tester, map[string]any{
		"actor": map[string]string{"kind": "session", "id": tester.Token},
		"check": "proof", "commit": head, "carried_from": from, "reason": reason,
	})
}

func (r *approvalCommitRig) refuseRangeCarry(t *testing.T, tester testserver.TourCaller, from, head string) {
	t.Helper()
	const reason = "The check's inputs at the earlier head still apply."
	for _, endpoint := range []string{"/dry-run", ""} {
		response := r.sendRangeCarry(t, tester, endpoint, from, head, reason)
		apitest.RequireRefused(t, response, http.StatusConflict, "CARRY_RANGE_NOT_CONFIRMED")
	}
	r.requireRangeResultCount(t, head, 0)
}

func (r *approvalCommitRig) requireRangeResultCount(t *testing.T, head string, want int64) {
	t.Helper()
	if got := apitest.CountRows(t, r.f.Database, `select count(*) from check_results
		where issue_key = $1 and check_block_id = 'proof' and commit_sha = $2`, r.f.Issue.Key, head); got != want {
		t.Fatalf("stored proof results at %s = %d, want %d", head, got, want)
	}
}

func (r *approvalCommitRig) mergerMergesMain(t *testing.T) (string, testserver.TourCaller, func() bool) {
	t.Helper()
	attempt, worker, launchReady := r.mergerLaunchesAtTheReportedHead(t)
	r.readHead(t, r.forward, "main")
	r.Settle(t)
	return attempt, worker, launchReady
}

// mergerLaunchesAtTheReportedHead takes the ready merger's task and launches it at the reported
// head. It returns the attempt, the merger's worker and a read of whether the merger's task can
// launch.
func (r *approvalCommitRig) mergerLaunchesAtTheReportedHead(t *testing.T) (string, testserver.TourCaller, func() bool) {
	t.Helper()
	f := r.f
	merger := r.mergerSlot(t)
	if !merger.Ready {
		t.Fatalf("the delivery that passed at %s has no ready merger: %+v", r.reported, merger)
	}
	attempt := testserver.TakeGeneratedRolesTask(t, f, merger)
	worker := f.Worker(t, "session-approval-merger")
	r.launch(t, attempt, worker, r.reported, true)
	return attempt, worker, func() bool {
		t.Helper()
		return apitest.TaskSlotIn(t, f.Workflow(t), merger.ID).LaunchReady
	}
}

func (r *approvalCommitRig) mergerSlot(t *testing.T) workflowstore.TaskSlot {
	t.Helper()
	slots := generatedRoleSlots(r.f.Workflow(t), "join", "review", "test", "accept")
	at := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == "merger" })
	if at < 0 {
		t.Fatalf("the delivery that passed at %s has no merger: %+v", r.reported, slots)
	}
	return slots[at]
}

func (r *approvalCommitRig) botReadiness(head string, results mergebot.IssueResults) mergebot.Readiness {
	return r.botReadinessWith(head, results, nil)
}

// botReadinessWith is botReadiness on a pull request whose GitHub readiness read change, when given,
// alters first.
func (r *approvalCommitRig) botReadinessWith(head string, results mergebot.IssueResults, change func(*mergewindow.PullRequest)) mergebot.Readiness {
	project, _, _ := strings.Cut(r.f.Issue.Key, "-")
	own := deliveryrank.Base{Issue: r.f.Issue.Key, Project: project, Board: "a"}
	priority := 1
	pull := mergewindow.PullRequest{Number: apitest.SettlementPull, Head: head, FactsHead: head, ChecksHead: head, HeadRef: "legion/work", BaseRef: "main",
		Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: r.f.Issue.Key, Project: project, Priority: &priority, BoardRank: "a",
			Ranked: deliveryrank.Ranked{Own: own, Effective: own}}}
	mergewindowtest.SetGitHubInputs(&pull, "base")
	if change != nil {
		change(&pull)
	}
	return mergebot.Ready(pull, mergewindow.Admission{Number: apitest.SettlementPull, Head: head, Kind: mergewindow.Free}, results, "main", "base", 0)
}

// requireDeliveryKept requires that join's delivery at head was not sent back: its receipt is
// pass, it has one attempt, it is not ready, and the return answers not held and writes nothing.
func (r *approvalCommitRig) requireDeliveryKept(t *testing.T, head string) {
	t.Helper()
	held, err := delivery.GateReaderReturnUncarriedTaskHeadsForTest((*delivery.CheckStatesSettlerTaskGateForTest(r.settler)), t.Context(), r.f.Issue.Key)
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
	forward, tip, release               string
	gate                                *delivery.GateReader
	deps                                core.Deps
	settler, publisher                  *delivery.CheckStatesSettlerForTest
	join, review, test, accept          string
	receipt, reviewReceipt, testReceipt string
	reviewBinding                       string
	reviewer, owner                     testserver.TourCaller
	checks                              []string
}

func newApprovalCommitRig(t *testing.T) *approvalCommitRig {
	t.Helper()
	return newApprovalCommitRigWith(t, false)
}

func newApprovalCommitRigWith(t *testing.T, manualResults bool) *approvalCommitRig {
	t.Helper()
	return newApprovalCommitRigOf(t, manualResults, "", "proof")
}

// approvalBranch is the head branch of the rig's pull request (apitest.WriteHeadOnBase).
const approvalBranch = "legion/work"

// newApprovalCommitRigOf is the rig whose tester's check set is the ordinary Verification checks
// named, each passed at the reported head through the results route. With branch set, each check
// names that branch, so the merge bot's interim waiver of a check with no result is off.
func newApprovalCommitRigOf(t *testing.T, manualResults bool, branch string, checks ...string) *approvalCommitRig {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	r := &approvalCommitRig{f: testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}, checks: checks}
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
	branches := approvalBranchTransport{next: transport, tip: func(branch string) (string, bool) {
		switch {
		case branch == "release":
			return r.release, true
		case branch != "main":
			return "", false
		case r.tip != "":
			return r.tip, true
		}
		return r.base, true
	}}
	deps.GitHub = r.h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: branches}))
	deps.ConflictWorker = r.h.Evaluator.Worker
	owner, name, _ := strings.Cut(repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, name)
	if err != nil {
		t.Fatal(err)
	}
	transport.ContentsToken = token
	r.deps = deps
	r.setManualResults(manualResults)
	if (*delivery.CheckStatesSettlerTaskGateForTest(r.settler)) == nil {
		t.Fatal("the settler has no task gate")
	}

	// The tester's check set: the ordinary Verification checks, which the settler publishes from
	// the results recorded through the results route.
	var blocks []string
	for _, check := range r.checks {
		attributes := apitest.CiCheckOrdinary
		if branch != "" {
			attributes += ` branches="` + branch + `"`
		}
		blocks = append(blocks, apitest.CheckStatesBlock(check, attributes, "Exercise the delivered work at the pull request head."))
	}
	verification := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", strings.Join(blocks, "\n"))
	testserver.AwaitSettled(t, f.Database, verification.Artifact.ID)
	r.prove(t, r.reported)
	r.Settle(t)

	r.owner = f.Worker(t, "session-approval-architect")
	apitest.WantStatus(t, "the daemon names the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: r.owner.Token}}}), http.StatusOK)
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

func (r *approvalCommitRig) setManualResults(on bool) {
	api.ServerDepsForTest(r.f.Served).ForwardMergeManualResults = on
	r.deps.ForwardMergeManualResults = on
	r.gate = delivery.NewGateReader(r.deps, r.h.Evaluator.Worker)
	r.settler = delivery.NewCheckStatesSettlerForTest(r.deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	r.publisher = delivery.NewCheckStatesSettlerForTest(r.deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
	(*delivery.CheckStatesSettlerTaskGateForTest(r.publisher)) = nil
}

// approvalBranchTransport answers GitHub's exact branch reads of main, with the rig's tip (the
// recorded base unless a case moved main past it), and of release, with the rig's release, and
// passes every other request on. A read whose answer is empty fails with 502, as a read GitHub
// does not answer.
type approvalBranchTransport struct {
	next http.RoundTripper
	tip  func(branch string) (sha string, served bool)
}

func (b approvalBranchTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	_, branch, found := strings.Cut(request.URL.Path, "/repos/"+mergewindowtest.Repo+"/git/ref/heads/")
	tip, served := b.tip(branch)
	if request.Method != http.MethodGet || !found || !served {
		return b.next.RoundTrip(request)
	}
	answer := httptest.NewRecorder()
	if tip == "" {
		answer.WriteHeader(http.StatusBadGateway)
		return answer.Result(), nil
	}
	answer.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(answer, `{"ref":"refs/heads/%s","object":{"sha":%q,"type":"commit"}}`, branch, tip)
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
		verified_head_repository = repo, verified_repository_head_sha = head_sha, verified_repository_event_at = event_at,
		verified_repository_pull_repository_id = pull_repository_id, verified_repository_pull_request_id = pull_request_id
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

func settleRounds(t *testing.T, settler *delivery.CheckStatesSettlerForTest, issue string) {
	t.Helper()
	for range 8 {
		more, err := delivery.CheckStatesSettlerSettleRoundForTest(settler, t.Context(), issue)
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
	return r.launchNumber(t, attempt, 1, worker, head, onPull)
}

func (r *approvalCommitRig) launchNumber(t *testing.T, attempt string, number int, worker testserver.TourCaller, head string, onPull bool) string {
	t.Helper()
	binding := uuid.NewString()
	launch := map[string]any{
		"team_run": r.f.Team, "session": worker.Token, "binding_id": binding, "agent_key": worker.Token,
		"repository": mergewindowtest.Repo, "revision": head, "readiness_revision": r.f.LaunchRevision(t, attempt),
	}
	if onPull {
		launch["pull_request"] = apitest.SettlementPull
	}
	apitest.WantStatus(t, fmt.Sprintf("confirm launch %d at %s", number, head), r.f.Call(t, http.MethodPut,
		fmt.Sprintf("/runs/%s/launches/%d", attempt, number)+apitest.DurableReportBind, r.f.Daemon, launch), http.StatusOK)
	return binding
}

// prove records a pass of each Verification check of the rig at head through the results route.
func (r *approvalCommitRig) prove(t *testing.T, head string) {
	t.Helper()
	for _, check := range r.checks {
		recorded := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record "+check+"'s pass at "+head, testserver.RecordResultAsRole(t, r.f.Handler, r.f.Issue.Key, "",
			apitest.ResultBody(check, "pass", head, map[string]any{"observed": "The delivered work passed at " + head + "."})), http.StatusCreated)).Result
		if recorded.ID == "" || recorded.CommitSHA != head || recorded.Verdict != "pass" {
			t.Fatalf("%s's result at %s is %+v; want a pass at that commit", check, head, recorded)
		}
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
}

func (r *approvalCommitRig) requireRejoin(t *testing.T, moved string) (join string) {
	t.Helper()
	f := r.f
	join = f.Take(t, "join", f.Team)
	if join == r.join {
		t.Fatalf("the take after the return gave the old attempt %s", join)
	}
	r.Run(t, join, f.Worker(t, "session-approval-joiner-2"), moved, true, "")
	if got := approvalReady(f.Workflow(t)); !slices.Equal(got, []string{"review", "test"}) {
		t.Fatalf("ready after join reported %s = %q; want review and test", moved, got)
	}
	// No pass of an earlier head is carried to the ordinary commit: each Verification check fails
	// at it until the tester records a new result there.
	r.requireGate(t, "after join reported the new head", moved, false, append([]string{"task_check:review", "task_check:test"}, r.checks...)...)
	return join
}

func (r *approvalCommitRig) requireRerun(t *testing.T, moved, join string) {
	t.Helper()
	f := r.f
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
	w := f.Workflow(t)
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
