package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const lifecycleNextHead = "abcdef0123456789abcdef0123456789abcdef01"

func joinedTask() map[string]any {
	return map[string]any{"id": "join", "role": "joiner", "merges": true}
}

func reviewOfJoin(id string) map[string]any {
	return map[string]any{"id": id, "role": "reviewer", "attests": []string{"join"}}
}

func taskSlotIn(t *testing.T, w workflowstore.TaskWorkflow, task string) workflowstore.TaskSlot {
	t.Helper()
	for _, slot := range w.Tasks {
		if slot.ID == task {
			return slot
		}
	}
	t.Fatalf("workflow has no task %s", task)
	return workflowstore.TaskSlot{}
}

func taskAttemptIn(t *testing.T, w workflowstore.TaskWorkflow, id string) workflowstore.TaskAttempt {
	t.Helper()
	for _, attempt := range w.Attempts {
		if attempt.ID == id {
			return attempt
		}
	}
	t.Fatalf("workflow has no attempt %s", id)
	return workflowstore.TaskAttempt{}
}

func (f taskSettlementFixture) reportJoin(t *testing.T, attempt, checkout, head string) tourCaller {
	t.Helper()
	worker := f.worker(t, "session-joiner")
	f.reportFor(t, attempt, f.confirmAt(t, attempt, worker, checkout), worker,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: head})
	return worker
}

func (f taskSettlementFixture) reportReview(t *testing.T, attempt, binding string, worker tourCaller, verdict string) report.Receipt {
	t.Helper()
	return f.reportFor(t, attempt, binding, worker, report.Facts{
		Summary: "Review " + verdict, Verdict: verdict, Commit: taskWorkflowHead, Body: "{}",
	})
}

func TestTaskTakenWithoutLaunchCanRetakeAfterInputsChange(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("fail"), reviewOfJoin("held"))
	join := f.take(t, "join", f.team)
	joiner := f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
	heldPath := "/tasks/held/take"
	originalRequest := takeTaskBody(f.team, uuid.NewString(), f.revision(t, "held"))
	held := decodeBody[taskTakeResult](t, wantStatus(t, "take and wait before confirming the held checker",
		f.call(t, http.MethodPost, heldPath, f.daemon, originalRequest), http.StatusOK)).Attempt
	wantStatus(t, "the same team cannot replace its unconfirmed attempt on unchanged inputs",
		f.call(t, http.MethodPost, heldPath, f.daemon, takeTaskBody(f.team, uuid.NewString(), f.revision(t, "held"))), http.StatusConflict)
	fail := f.take(t, "fail", f.team)
	reviewer := f.worker(t, "session-reviewer")
	f.reportReview(t, fail, f.confirmAt(t, fail, reviewer, taskWorkflowHead), reviewer, "fail")
	newJoin := taskSlotIn(t, f.workflow(t), "join").Attempt
	if newJoin == "" || newJoin == join {
		t.Fatalf("the unconfirmed checker held the round open: join is %q, wanted a successor to %s", newJoin, join)
	}
	f.reportFor(t, newJoin, f.confirmAt(t, newJoin, joiner, taskWorkflowHead), joiner,
		report.Facts{Summary: "Joined the corrected work", Verdict: "pass", Commit: lifecycleNextHead})
	writeHead(t, f.database, settlementRepo, settlementPull, lifecycleNextHead, "open", f.issue.Key)

	f.requireLaunchReady(t, held, false)
	wantStatus(t, "refuse the launch bound to the old inputs", f.call(t, http.MethodPut, "/runs/"+held+"/launches/1", f.daemon, map[string]any{
		"team_run": f.team, "session": reviewer.Token, "binding_id": uuid.NewString(), "readiness_revision": f.launchRevision(t, held),
	}), http.StatusConflict)
	revision := f.revision(t, "held")
	wantStatus(t, "another team cannot take the held checker's replacement", f.call(t, http.MethodPost, heldPath, f.daemon,
		takeTaskBody(uuid.NewString(), uuid.NewString(), revision)), http.StatusConflict)
	next := f.take(t, "held", f.team)
	if next == held {
		t.Fatalf("the replacement reused immutable attempt %s", held)
	}
	wantStatus(t, "the old request cannot revive its grant", f.call(t, http.MethodPost, heldPath, f.daemon, originalRequest), http.StatusConflict)
	if inputs := taskAttemptIn(t, f.workflow(t), next).Inputs; !slices.Equal(inputs, []workflowstore.AttemptInput{{Attempt: newJoin, Attests: true}}) {
		t.Fatalf("replacement uses %+v, want the new joined attempt %s", inputs, newJoin)
	}
	f.confirmAt(t, next, reviewer, lifecycleNextHead)
}

func TestTaskPlanCancellationSettlesItsLastOwedRoundMember(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("fail"), reviewOfJoin("owed"))
	join := f.take(t, "join", f.team)
	f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
	fail, owed := f.take(t, "fail", f.team), f.take(t, "owed", f.team)
	reviewer := f.worker(t, "session-reviewer")
	f.confirmAt(t, owed, reviewer, taskWorkflowHead)
	failure := f.reportReview(t, fail, f.confirmAt(t, fail, reviewer, taskWorkflowHead), reviewer, "fail")
	if rounds := f.workflow(t).FailureRounds; len(rounds) != 1 || !slices.Contains(rounds[0].Members, owed) {
		t.Fatalf("the first failure did not leave the confirmed review owed: %+v", rounds)
	}

	plan := map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{joinedTask(), reviewOfJoin("fail")}}
	wantStatus(t, "select the plan that removes the owed reviewer", f.call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.daemon, plan), http.StatusOK)
	after := f.workflow(t)
	next := taskSlotIn(t, after, "join").Attempt
	if next == "" || next == join || len(after.FailureRounds) != 0 || len(after.Attempts) != 4 {
		t.Fatalf("cancelling the last owed reviewer did not finish the round and reopen exactly once: %+v", after)
	}
	if skipped := taskAttemptIn(t, after, owed); skipped.Report != nil || skipped.PassStands || skipped.Current {
		t.Fatalf("the cancelled member left a current pass: %+v", skipped)
	}
	if findings := taskAttemptIn(t, after, next).Findings; !slices.Equal(findings, []string{failure.ID}) {
		t.Fatalf("the replacement got %+v, want only the real failure receipt %s", findings, failure.ID)
	}
}

func TestTaskReviewCannotConfirmAtHeadOlderThanItsReportedContribution(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("review"))
	join := f.take(t, "join", f.team)
	f.reportJoin(t, join, taskWorkflowHead, lifecycleNextHead)
	attempt := f.take(t, "review", f.team)
	worker := f.worker(t, "session-reviewer")
	body := map[string]any{
		"team_run": f.team, "session": worker.Token, "binding_id": uuid.NewString(), "agent_key": worker.Token,
		"repository": settlementRepo, "pull_request": settlementPull, "readiness_revision": f.launchRevision(t, attempt),
	}
	path := "/runs/" + attempt + "/launches/1"
	wantStatus(t, "refuse the pull request's old recorded head while the contribution is already newer",
		f.call(t, http.MethodPut, path, f.daemon, body), http.StatusConflict)
	writeHead(t, f.database, settlementRepo, settlementPull, lifecycleNextHead, "open", f.issue.Key)
	body["readiness_revision"] = f.launchRevision(t, attempt)
	answer := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the same attempt after the pull request catches up",
		f.call(t, http.MethodPut, path, f.daemon, body), http.StatusOK))
	if answer.Placement == nil || answer.Placement.Revision != lifecycleNextHead {
		t.Fatalf("confirmation %+v did not bind the contribution's head %s", answer, lifecycleNextHead)
	}
	facts := report.Facts{Summary: "Review done", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"}
	binding := body["binding_id"].(string)
	requireRefused(t, f.submit(t, attempt, uuid.NewString(), worker, facts), http.StatusConflict, "RUN_REPORT_CONFLICT")
	requireRefused(t, f.submit(t, attempt, binding, f.worker(t, "other-reviewer"), facts), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	requireRefused(t, f.submit(t, attempt, binding, worker, facts), http.StatusBadRequest, "RUN_REPORT_INPUT")
	if rejected := taskAttemptIn(t, f.workflow(t), attempt); rejected.Report != nil {
		t.Fatalf("the wrong revision left a report: %+v", rejected.Report)
	}

	corrected := facts
	corrected.Commit = lifecycleNextHead
	receipt := f.reportFor(t, attempt, binding, worker, corrected)
	replay := f.reportFor(t, attempt, binding, worker, corrected)
	if replay.ID != receipt.ID {
		t.Fatalf("the corrected report replay returned receipt %q, want %q", replay.ID, receipt.ID)
	}
	requireRefused(t, f.submit(t, attempt, binding, worker, facts), http.StatusConflict, "RUN_REPORT_CONFLICT")
	if after := taskAttemptIn(t, f.workflow(t), attempt); !after.PassStands || after.Report == nil || after.Report.Commit != lifecycleNextHead {
		t.Fatalf("the pass on the reported contribution did not stand: %+v", after)
	}
}

func TestTaskReleasedDuringFailureRoundRetakeIncludesExactFindings(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("fail"), reviewOfJoin("owed"))
	join := f.take(t, "join", f.team)
	f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
	fail, owed := f.take(t, "fail", f.team), f.take(t, "owed", f.team)
	reviewer := f.worker(t, "session-reviewer")
	owedBinding := f.confirmAt(t, owed, reviewer, taskWorkflowHead)
	failure := f.reportReview(t, fail, f.confirmAt(t, fail, reviewer, taskWorkflowHead), reviewer, "fail")
	close := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close custody before the other review arrives",
		f.call(t, http.MethodPost, "/tasks/join/release/close", f.daemon, map[string]string{"team_run": f.team, "attempt": join}), http.StatusOK))
	if close.ReleaseID == "" || !slices.Equal(close.Launches, []workflowstore.LaunchEnd{{Attempt: join, Number: 1}}) {
		t.Fatalf("close reply has wrong release proof: %+v", close)
	}
	finding := f.reportReview(t, owed, owedBinding, reviewer, "fail")
	between := f.workflow(t)
	if len(between.FailureRounds) != 0 || taskSlotIn(t, between, "join").Attempt != join || len(between.Attempts) != 3 {
		t.Fatalf("finishing a round opened a new attempt during release: %+v", between)
	}
	wantStatus(t, "open after the closed task's launch ends", f.call(t, http.MethodPost, "/tasks/join/release/open", f.daemon, map[string]any{
		"team_run": f.team, "release_id": close.ReleaseID, "ended": close.Launches,
	}), http.StatusOK)
	newTeam := uuid.NewString()
	next := f.take(t, "join", newTeam)
	if next == join {
		t.Fatalf("retake restored the released attempt %s", join)
	}
	want := []string{failure.ID, finding.ID}
	slices.Sort(want)
	got := taskAttemptIn(t, f.workflow(t), next).Findings
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("retake received findings %v, want exactly the two round receipts %v", got, want)
	}
}

func TestTaskConfirmedLaunchCanReceiveNoticeAfterInputReopens(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("fail"),
		map[string]any{"id": "notice", "role": "reviewer", "needs": []string{"join"}}, reviewOfJoin("unconfirmed"))
	join := f.take(t, "join", f.team)
	f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
	notice, fail, unconfirmed := f.take(t, "notice", f.team), f.take(t, "fail", f.team), f.take(t, "unconfirmed", f.team)
	worker := f.worker(t, "session-reviewer")
	other := f.worker(t, "session-other")
	f.confirmAt(t, notice, worker, taskWorkflowHead)
	query := "/runs/" + notice + "/launches/1?task=notice"
	wantStatus(t, "the bound launch can receive a message", f.call(t, http.MethodGet, query, worker, nil), http.StatusOK)
	f.reportReview(t, fail, f.confirmAt(t, fail, other, taskWorkflowHead), other, "fail")
	if next := taskSlotIn(t, f.workflow(t), "join").Attempt; next == "" || next == join {
		t.Fatalf("failure did not reopen the input while its dependent was running: %q", next)
	}
	wantStatus(t, "refuse to start a new launch on the changed input", f.call(t, http.MethodPut,
		"/runs/"+unconfirmed+"/launches/1", f.daemon, map[string]any{
			"team_run": f.team, "session": other.Token, "binding_id": uuid.NewString(), "readiness_revision": f.launchRevision(t, unconfirmed),
		}), http.StatusConflict)
	wantStatus(t, "the bound session can receive a notice about its changed input", f.call(t, http.MethodGet, query, worker, nil), http.StatusOK)
	wantStatus(t, "the other session cannot receive the notice", f.call(t, http.MethodGet, query, other, nil), http.StatusForbidden)
	wantStatus(t, "close the notice task", f.call(t, http.MethodPost, "/tasks/notice/release/close", f.daemon,
		map[string]string{"team_run": f.team, "attempt": notice}), http.StatusOK)
	wantStatus(t, "a closed task cannot receive the notice", f.call(t, http.MethodGet, query, worker, nil), http.StatusConflict)
}
