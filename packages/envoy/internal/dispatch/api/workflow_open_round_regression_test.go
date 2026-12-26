package api

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func failedBuild() checkStateAt {
	return checkStateAt{check: "build", state: "no", reason: "fail", ciCase: "failure", version: 1}
}

func TestTaskCIFailureReassignsAReportedFixWhileItsReviewIsOwed(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("owed"))
	join := f.take(t, "join", f.team)
	joiner := f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
	owed := f.take(t, "owed", f.team)
	reviewer := f.worker(t, "session-reviewer")
	binding := f.confirmAt(t, owed, reviewer, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, failedBuild())
	first := f.workflow(t)
	if len(first.CIFailures) != 1 || len(first.FailureRounds) != 1 || !slices.Contains(first.FailureRounds[0].Members, owed) {
		t.Fatalf("the first CI failure did not leave the overlapping review owed: %+v", first)
	}
	original := first.CIFailures[0]
	fixed := f.reportFor(t, original.Fix, f.confirmAt(t, original.Fix, joiner, taskWorkflowHead), joiner,
		report.Facts{Summary: "First CI fix", Verdict: "pass", Commit: lifecycleNextHead})
	before := f.workflow(t)
	if len(before.FailureRounds) != 1 || before.FailureRounds[0].ID != original.Round {
		t.Fatalf("the overlapping check no longer holds the original round: %+v", before.FailureRounds)
	}
	writeHead(t, f.database, settlementRepo, settlementPull, lifecycleNextHead, "open", f.issue.Key)
	f.publishAt(t, lifecycleNextHead, nil, failedBuild())
	f.publishAt(t, lifecycleNextHead, nil, failedBuild())
	after := f.workflow(t)
	if len(after.CIFailures) != 2 || len(after.FailureRounds) != 1 {
		t.Fatalf("two distinct failures with one owed review require two failures and one round: %+v", after)
	}
	newFailure := after.CIFailures[1]
	slot := taskSlotIn(t, after, "join")
	active := taskAttemptIn(t, after, slot.Attempt)
	if after.CIFailures[0].Head != taskWorkflowHead || after.CIFailures[0].Fix != original.Fix ||
		newFailure.Head != lifecycleNextHead || newFailure.Round != original.Round || newFailure.Source != original.Fix ||
		newFailure.Fix != slot.Attempt || slot.Attempt == original.Fix || slot.TeamRun != f.team || !slot.LaunchReady ||
		active.Report != nil || !slices.Contains(active.Findings, fixed.ID) || !slices.Contains(after.FailureRounds[0].Members, owed) ||
		!slices.Contains(after.FailureRounds[0].Members, active.ID) {
		t.Fatalf("the new CI failure has no newly assigned fix with both rounds of evidence: failure=%+v slot=%+v attempt=%+v members=%+v", newFailure, slot, active, after.FailureRounds[0].Members)
	}
	f.reportReview(t, owed, binding, reviewer, "pass")
	f.reportFor(t, active.ID, f.confirmAt(t, active.ID, joiner, lifecycleNextHead), joiner,
		report.Facts{Summary: "Second CI fix", Verdict: "pass", Commit: strings.Repeat("b", 40)})
	finished := f.workflow(t)
	if len(finished.FailureRounds) != 0 || taskSlotIn(t, finished, "join").Attempt != active.ID {
		t.Fatalf("the second fix and owed review did not finish the one round: %+v", finished)
	}
}

func TestTaskReviewFailureAfterCIReportReopensTheFinishedFix(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("owed"))
	join := f.take(t, "join", f.team)
	joiner := f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
	owed := f.take(t, "owed", f.team)
	reviewer := f.worker(t, "session-reviewer")
	binding := f.confirmAt(t, owed, reviewer, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, failedBuild())
	first := f.workflow(t)
	if len(first.CIFailures) != 1 || len(first.FailureRounds) != 1 || !slices.Contains(first.FailureRounds[0].Members, owed) {
		t.Fatalf("the first CI failure did not capture the pending review: %+v", first)
	}
	fix := first.CIFailures[0].Fix
	fixed := f.reportFor(t, fix, f.confirmAt(t, fix, joiner, taskWorkflowHead), joiner,
		report.Facts{Summary: "Fixed the build", Verdict: "pass", Commit: lifecycleNextHead})
	failure := f.reportReview(t, owed, binding, reviewer, "fail")
	after := f.workflow(t)
	slot := taskSlotIn(t, after, "join")
	current := taskAttemptIn(t, after, slot.Attempt)
	if slot.Attempt == join || slot.Attempt == fix || slot.TeamRun != f.team || !slot.LaunchReady || current.Report != nil ||
		!slices.Contains(current.Findings, failure.ID) || !slices.Contains(current.Findings, fixed.ID) || len(after.FailureRounds) != 0 {
		t.Fatalf("the late failed review did not reopen the finished fix with the exact finding: slot=%+v attempt=%+v rounds=%+v", slot, current, after.FailureRounds)
	}
}

func TestTaskRetakeTransfersActiveCIFixAndItsFindings(t *testing.T) {
	contributor := map[string]any{"id": "work", "role": "implementer", "merges": false}
	joinTask := joinedTask()
	joinTask["needs"] = []string{"work"}
	reviewWork := map[string]any{"id": "review-work", "role": "reviewer", "attests": []string{"work"}}
	f := newTaskSettlementFixture(t, contributor, joinTask, reviewWork, reviewOfJoin("review-join"))
	firstWork := f.take(t, "work", f.team)
	implementer := f.worker(t, "session-implementer")
	f.reportFor(t, firstWork, f.confirm(t, firstWork, f.team, implementer), implementer,
		report.Facts{Summary: "First input", Commit: strings.Repeat("a", 40), Body: "{}"})
	join := f.take(t, "join", f.team)
	joiner := f.worker(t, "session-joiner")
	joinReceipt := f.reportFor(t, join, f.confirmAt(t, join, joiner, taskWorkflowHead), joiner,
		report.Facts{Summary: "First join", Verdict: "pass", Commit: taskWorkflowHead})
	owed := f.take(t, "review-join", f.team)
	reviewer := f.worker(t, "session-reviewer")
	owedBinding := f.confirmAt(t, owed, reviewer, taskWorkflowHead)
	f.publishAt(t, taskWorkflowHead, nil, failedBuild())
	before := f.workflow(t)
	if len(before.CIFailures) != 1 || len(before.FailureRounds) != 1 {
		t.Fatalf("the joined failure did not open a fix: %+v", before)
	}
	oldFix := before.CIFailures[0].Fix
	if attempt := taskAttemptIn(t, before, oldFix); attempt.Report != nil || len(attempt.Launches) != 0 || !slices.Contains(attempt.Findings, joinReceipt.ID) {
		t.Fatalf("original fix is not an unstarted member with its exact finding: %+v", attempt)
	}
	workCheck := f.take(t, "review-work", f.team)
	f.reportFor(t, workCheck, f.confirm(t, workCheck, f.team, reviewer), reviewer,
		report.Facts{Summary: "Input needs work", Verdict: "fail", Commit: strings.Repeat("a", 40), Body: "{}"})
	nextWork := taskSlotIn(t, f.workflow(t), "work").Attempt
	if nextWork == "" || nextWork == firstWork {
		t.Fatalf("the independent failed review did not reopen the input: %s", nextWork)
	}
	f.reportFor(t, nextWork, f.confirm(t, nextWork, f.team, implementer), implementer,
		report.Facts{Summary: "Changed input", Commit: strings.Repeat("b", 40), Body: "{}"})
	newFix := f.take(t, "join", f.team)
	if newFix == oldFix {
		t.Fatalf("take restored the old fix's immutable input: %s", oldFix)
	}
	after := f.workflow(t)
	replacement := taskAttemptIn(t, after, newFix)
	if len(after.FailureRounds) != 1 || slices.Contains(after.FailureRounds[0].Members, oldFix) ||
		!slices.Contains(after.FailureRounds[0].Members, newFix) || len(after.CIFailures) != 1 || after.CIFailures[0].Fix != newFix ||
		!slices.Equal(replacement.Inputs, []workflowstore.AttemptInput{{Attempt: nextWork}}) || !slices.Equal(replacement.Findings, []string{joinReceipt.ID}) {
		t.Errorf("replacement %+v did not inherit the exact open fix and finding: rounds=%+v CI=%+v", replacement, after.FailureRounds, after.CIFailures)
	}
	f.reportReview(t, owed, owedBinding, reviewer, "pass")
	f.reportFor(t, newFix, f.confirmAt(t, newFix, joiner, taskWorkflowHead), joiner,
		report.Facts{Summary: "Fixed the build for the changed input", Verdict: "pass", Commit: lifecycleNextHead})
	if finished := f.workflow(t); len(finished.FailureRounds) != 0 || taskSlotIn(t, finished, "join").Attempt != newFix {
		t.Fatalf("the superseded unreported fix still blocks round completion: %+v", finished.FailureRounds)
	}
}

func TestTaskRetakeKeepsTheClosedRoundFindingAfterInputReplacement(t *testing.T) {
	contributor := map[string]any{"id": "work", "role": "implementer", "merges": false}
	joinTask := joinedTask()
	joinTask["needs"] = []string{"work"}
	reviewTask := map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work", "join"}}
	f := newTaskSettlementFixture(t, contributor, joinTask, reviewTask)
	work := f.take(t, "work", f.team)
	implementer := f.worker(t, "session-implementer")
	reportWork := func(id, head string) {
		t.Helper()
		f.reportFor(t, id, f.confirm(t, id, f.team, implementer), implementer,
			report.Facts{Summary: "Work for the join", Commit: head, Body: "{}"})
	}
	reportWork(work, strings.Repeat("a", 40))
	join := f.take(t, "join", f.team)
	f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
	review := f.take(t, "review", f.team)
	reviewer := f.worker(t, "session-reviewer")
	receipt := f.reportFor(t, review, f.confirm(t, review, f.team, reviewer), reviewer, report.Facts{
		Summary: "Both changes need work", Verdict: "fail", Commit: taskWorkflowHead, Body: "{}", FailedTasks: []string{"work", "join"},
	})
	closed := f.workflow(t)
	newWork, pendingJoin := taskSlotIn(t, closed, "work").Attempt, taskSlotIn(t, closed, "join").Attempt
	if len(closed.FailureRounds) != 0 || newWork == work || pendingJoin == join ||
		!slices.Equal(taskAttemptIn(t, closed, pendingJoin).Findings, []string{receipt.ID}) {
		t.Fatalf("the completed review did not reopen both named tasks with its exact finding: %+v", closed)
	}
	reportWork(newWork, strings.Repeat("b", 40))
	replacement := f.take(t, "join", f.team)
	after := taskAttemptIn(t, f.workflow(t), replacement)
	if after.ID == pendingJoin || !slices.Equal(after.Findings, []string{receipt.ID}) ||
		!slices.Equal(after.Inputs, []workflowstore.AttemptInput{{Attempt: newWork}}) {
		t.Fatalf("retaking the unopened join lost the original finding or kept its old input: %+v", after)
	}
}
