package api

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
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

// confirmWithoutLaunchIdentity confirms attempt's launch while GitHub does not answer, so the launch
// records no GitHub IDs, as a launch whose GitHub read failed does. Dispatch's observation of the
// pull is not attributed to the issue yet: the pull_request webhook recorded it with its IDs before
// its attribution named the issue. GitHub answers again after the launch.
func (f taskSettlementFixture) confirmWithoutLaunchIdentity(t *testing.T, attempt string, worker tourCaller) string {
	t.Helper()
	seedExec(t, f.database, "the webhook's observation of the pull is not attributed to the issue yet",
		`update pull_request_heads set issue_key = null where repo = $1 and number = $2`, settlementRepo, settlementPull)
	f.github.answer(http.MethodGet, "/repos/"+settlementRepo, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	binding := f.confirmAt(t, attempt, worker, taskWorkflowHead)
	f.serveTaskPullIdentity(settlementRepo, settlementPull)
	return binding
}

// attributeSettlementPull records the open pull attributed to the issue, with its IDs and head
// repository, as the pull_request webhook records the event whose attribution names the issue.
func (f taskSettlementFixture) attributeSettlementPull(t *testing.T) {
	t.Helper()
	repositoryID, pullID := testPullIDs(settlementRepo, settlementPull)
	at := time.Now().UTC()
	if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, nil, delivery.PullRequestHead{
		Repo: settlementRepo, Number: settlementPull, HeadSHA: taskWorkflowHead, HeadRef: "legion/work",
		VerifiedHeadRepository: settlementRepo, PullRepositoryID: repositoryID, PullRequestID: pullID,
		BaseRef: "main", State: "open", IssueKey: &f.issue.Key, AttributionSource: "title", AttributionComplete: true,
		EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatalf("attribute %s#%d to %s: %v", settlementRepo, settlementPull, f.issue.Key, err)
	}
}

// reportJoinPendingUntilAttributed is reportJoin for a launch that recorded no GitHub IDs: its
// original report stays pending until the pull is attributed, and is then accepted once.
func (f taskSettlementFixture) reportJoinPendingUntilAttributed(t *testing.T, attempt string) (tourCaller, string, report.Receipt) {
	t.Helper()
	worker := f.worker(t, "session-joiner")
	binding := f.confirmWithoutLaunchIdentity(t, attempt, worker)
	receipt := f.requireReportPendingUntilAttributed(t, attempt, binding, worker,
		report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead}, func() { f.attributeSettlementPull(t) })
	return worker, binding, receipt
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
	worker := f.worker(t, "session-joiner")
	joinBinding := f.confirmAt(t, join, worker, taskWorkflowHead)
	f.reportFor(t, join, joinBinding, worker, report.Facts{Summary: "Joined work", Verdict: "pass", Commit: taskWorkflowHead})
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
		"team_run": f.team, "release_id": close.ReleaseID, "ended": []workflowstore.LaunchEnd{
			{Attempt: join, Number: 1, BindingID: joinBinding},
		},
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

func TestReleasedCheckerCanRetakeTheFrozenRoundWithoutReopeningItsInput(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("fail"), reviewOfJoin("owed"), reviewOfJoin("new"))
	join := f.take(t, "join", f.team)
	f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
	fail, owed := f.take(t, "fail", f.team), f.take(t, "owed", f.team)
	tester := f.worker(t, "session-first-check")
	reviewer := f.worker(t, "session-owed-reviewer")
	owedBinding := f.confirmAt(t, owed, reviewer, taskWorkflowHead)
	first := f.reportReview(t, fail, f.confirmAt(t, fail, tester, taskWorkflowHead), tester, "fail")

	closed := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "close the frozen reviewer",
		f.call(t, http.MethodPost, "/tasks/owed/release/close", f.daemon,
			map[string]string{"team_run": f.team, "attempt": owed}), http.StatusOK))
	wantStatus(t, "release the frozen reviewer after its launch ends", f.call(t, http.MethodPost, "/tasks/owed/release/open", f.daemon,
		map[string]any{"team_run": f.team, "release_id": closed.ReleaseID,
			"ended": []workflowstore.LaunchEnd{{Attempt: owed, Number: 1, BindingID: owedBinding}}}), http.StatusOK)
	between := f.workflow(t)
	if current := taskSlotIn(t, between, "join").Attempt; current != join || len(between.FailureRounds) != 1 {
		t.Fatalf("release reopened %s as %s or cleared its frozen round: %+v", join, current, between.FailureRounds)
	}
	if taskSlotIn(t, between, "new").Ready {
		t.Fatal("a check that was not frozen became ready")
	}

	replacement := f.take(t, "owed", f.team)
	if replacement == owed {
		t.Fatalf("retake reused released attempt %s", owed)
	}
	if inputs := taskAttemptIn(t, f.workflow(t), replacement).Inputs; !slices.Equal(inputs, []workflowstore.AttemptInput{{Attempt: join, Attests: true}}) {
		t.Fatalf("retake used inputs %+v, want the frozen input %s", inputs, join)
	}
	second := f.reportReview(t, replacement, f.confirmAt(t, replacement, reviewer, taskWorkflowHead), reviewer, "fail")
	after := f.workflow(t)
	next := taskSlotIn(t, after, "join").Attempt
	if next == "" || next == join || len(after.FailureRounds) != 0 {
		t.Fatalf("replacement report did not complete the frozen round: next %q, rounds %+v", next, after.FailureRounds)
	}
	if findings := taskAttemptIn(t, after, next).Findings; !slices.Contains(findings, first.ID) ||
		!slices.Contains(findings, second.ID) || len(findings) != 2 {
		t.Fatalf("new attempt findings = %v, want exactly %s and %s", findings, first.ID, second.ID)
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
	binding := f.confirmAt(t, notice, worker, taskWorkflowHead)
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
	begin := f.requestFor(t, http.MethodGet, query, f.daemon, nil)
	begin.Header.Set("X-Dispatch-Task-Session", worker.Token)
	begin.Header.Set("X-Dispatch-Task-Team", f.team)
	begin.Header.Set("X-Dispatch-Task-Binding", binding)
	wantStatus(t, "the old inputs still prevent a delegated task delivery", f.serve(begin), http.StatusConflict)
	wantStatus(t, "the bound session can receive a notice about its changed input", f.call(t, http.MethodGet, query, worker, nil), http.StatusOK)
	wantStatus(t, "the other session cannot receive the notice", f.call(t, http.MethodGet, query, other, nil), http.StatusForbidden)
	wantStatus(t, "close the notice task", f.call(t, http.MethodPost, "/tasks/notice/release/close", f.daemon,
		map[string]string{"team_run": f.team, "attempt": notice}), http.StatusOK)
	wantStatus(t, "a closed task cannot receive the notice", f.call(t, http.MethodGet, query, worker, nil), http.StatusConflict)
}
