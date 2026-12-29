package api

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)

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
	recordCurrentPullProof := func(revision string) {
		t.Helper()
		seedExec(t, f.database, "record the pull's verified repository at its exact head", `
			update pull_request_heads set attribution_complete = true,
				verified_head_repository = repo, verified_repository_head_sha = head_sha,
				verified_repository_event_at = event_at
			where repo = $1 and number = $2 and issue_key = $3 and head_sha = $4`,
			settlementRepo, settlementPull, f.issue.Key, revision)
		head, err := workflowstore.ReadTaskPullHead(t.Context(), f.database.Pool, settlementRepo, settlementPull)
		if err != nil || head.Head != revision || head.InRepository == nil || !*head.InRepository ||
			!head.AttributionComplete || !head.Identified() {
			t.Fatalf("the fixture did not record the identified same-repository pull at %s: %+v (%v)", revision, head, err)
		}
	}
	recordCurrentPullProof(taskWorkflowHead)
	join := f.take(t, "join", f.team)
	f.reportJoin(t, join, taskWorkflowHead, lifecycleNextHead)
	attempt := f.take(t, "review", f.team)
	worker := f.worker(t, "session-reviewer")
	body := map[string]any{
		"team_run": f.team, "session": worker.Token, "binding_id": uuid.NewString(), "agent_key": worker.Token,
		"repository": settlementRepo, "pull_request": settlementPull, "readiness_revision": f.launchRevision(t, attempt),
	}
	path := "/runs/" + attempt + "/launches/1" + durableReportBind
	wantStatus(t, "refuse the pull request's old recorded head while the contribution is already newer",
		f.call(t, http.MethodPut, path, f.daemon, body), http.StatusConflict)
	writeHead(t, f.database, settlementRepo, settlementPull, lifecycleNextHead, "open", f.issue.Key)
	body["readiness_revision"] = f.launchRevision(t, attempt)
	wantStatus(t, "refuse the new head until its repository is verified",
		f.call(t, http.MethodPut, path, f.daemon, body), http.StatusConflict)
	recordCurrentPullProof(lifecycleNextHead)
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

func TestSelectedTaskPlanCannotBeReplacedByPositionalPlan(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask())
	current := f.take(t, "join", f.team)
	worker := f.worker(t, "session-joiner")
	binding := f.confirmAt(t, current, worker, taskWorkflowHead)
	_, selected := f.workflowWithPlan(t)
	legacy := tourBearer("agent-token")
	body := defaultPlanBody(daemonSessionOf(legionProjectOf(f.issue.Key)), 2)

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			id := uuid.NewString()
			path := "/api/" + version + "/issues/" + f.issue.Key + "/plans/" + id
			send := func(caller tourCaller) {
				t.Helper()
				response := f.serve(f.request(t, apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: path}}, tourRequest{As: caller, Body: body}, ""))
				if caller.Broker == nil {
					requireRefused(t, response, http.StatusForbidden, "STEP_WRITER")
				} else {
					requireRefused(t, response, http.StatusBadRequest, "PLAN_INPUT")
				}
			}
			send(legacy)
			send(f.daemon)
			if _, found, err := workflowstore.PlanOfIssue(t.Context(), f.database.Pool, f.issue.Key, id); err != nil || found {
				t.Fatalf("refused plan %s was stored (found=%t): %v", id, found, err)
			}
		})
	}
	after, afterPlan := f.workflowWithPlan(t)
	if afterPlan != selected || taskSlotIn(t, after, "join").Attempt != current || !taskAttemptIn(t, after, current).Current {
		t.Fatalf("a positional refusal changed the selected plan or in-flight custody: %+v", after)
	}
	f.reportFor(t, current, binding, worker, report.Facts{Summary: "Reported after refusal", Verdict: "pass", Commit: taskWorkflowHead})
	removed := map[string]any{"source": "default", "generation": 3, "tasks": []map[string]any{{"id": "next", "role": "reviewer"}}}
	requireRefused(t, f.call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.daemon, removed), http.StatusBadRequest, "PLAN_INPUT")
	if after, afterPlan := f.workflowWithPlan(t); afterPlan != selected || taskAttemptIn(t, after, current).Report == nil {
		t.Fatalf("removing the producer without an archive changed the plan (%s) or lost its report: %+v", afterPlan, after)
	}
}

func TestTaskFieldsWithoutRoleRequireProvenPlanDaemon(t *testing.T) {
	f := newTaskWorkflowRig(t)
	path := "/plans/" + uuid.NewString()
	unproven := tourBearer("agent-token")
	project := legionProjectOf(f.issue.Key)
	requireRefused(t, f.call(t, http.MethodPut, path, unproven, defaultPlanBody(daemonSessionOf(project), 1)),
		http.StatusForbidden, "STEP_WRITER")
	wantStatus(t, "the proven daemon records a positional plan", f.call(t, http.MethodPut, path, f.daemon,
		defaultPlanBody(daemonSessionOf(project), 1)), http.StatusOK)
	body := withFields(defaultPlanBody(daemonSessionOf(project), 2), map[string]any{
		"tasks": []map[string]any{{"id": "default", "attests": []string{}}},
	})
	path = "/plans/" + uuid.NewString()
	requireRefused(t, f.call(t, http.MethodPut, path, unproven, body), http.StatusForbidden, "STEP_WRITER")
	requireRefused(t, f.call(t, http.MethodPut, path, f.daemon, body), http.StatusBadRequest, "PLAN_INPUT")
}

func TestOwnerPlanGroupSurvivesTheMountedWorkflowRead(t *testing.T) {
	t.Parallel()
	f := newTaskWorkflowRig(t)
	doc := createIssueDocument(t, f.handler, f.issue.Key, "plan.md", ":::plan_task{#build}\nBuild the change.\n:::\n")
	id := uuid.NewString()
	body := map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1,
		"plan_group": "owner", "tasks": []map[string]any{{"id": "build", "role": "implementer", "merges": false}},
	}
	type planFields struct {
		ID    string `json:"id"`
		Group string `json:"plan_group"`
	}
	written := decodeBody[planFields](t, wantStatus(t, "select the owner's task plan",
		f.call(t, http.MethodPut, "/plans/"+id, f.daemon, body), http.StatusOK))
	if written.ID != id || written.Group != "owner" {
		t.Errorf("plan write returned ID %q and plan_group %q, want %q and owner", written.ID, written.Group, id)
	}
	snapshot := decodeBody[struct {
		Issue string      `json:"issue"`
		Plan  *planFields `json:"plan"`
	}](t, wantStatus(t, "read the selected plan as a person",
		f.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
	if snapshot.Issue != f.issue.Key || snapshot.Plan == nil || snapshot.Plan.ID != id || snapshot.Plan.Group != "owner" {
		t.Fatalf("workflow did not return the selected owner-group plan %s of %s: %+v", id, f.issue.Key, snapshot.Plan)
	}
}

func TestFixedTaskPlanAcceptsEmptyAttestsLikeOmittedAttests(t *testing.T) {
	f := newTaskWorkflowRig(t)
	task := joinedTask()
	// The fixed default group keeps the plan's generation, so every write names one plan at generation 1.
	path := "/plans/" + uuid.NewString()
	for write := 1; write <= 3; write++ {
		if write == 2 {
			task["attests"] = []string{}
		}
		if write == 3 {
			task["agent"] = "different-agent"
		}
		response := f.call(t, http.MethodPut, path, f.daemon, map[string]any{
			"source": "default", "generation": 1, "plan_group": "default", "tasks": []map[string]any{task},
		})
		if write == 3 {
			requireRefused(t, response, http.StatusBadRequest, "PLAN_INPUT")
		} else {
			wantStatus(t, "select the unchanged fixed task definitions", response, http.StatusOK)
		}
	}
}

func TestReaddedDefaultTaskNeedsOldLaunchEndAndFreshCustody(t *testing.T) {
	for _, state := range []string{"running", "closed"} {
		t.Run(state, func(t *testing.T) {
			owed := map[string]any{"id": "owed", "role": "reviewer"}
			f := newTaskSettlementFixture(t, joinedTask(), owed)
			revision := f.revision(t, "owed")
			takePath := "/tasks/owed/take"
			originalTake := takeTaskBody(f.team, uuid.NewString(), revision)
			old := decodeBody[taskTakeResult](t, wantStatus(t, "take owed",
				f.call(t, http.MethodPost, takePath, f.daemon, originalTake), http.StatusOK)).Attempt
			worker := f.worker(t, "session-reviewer")
			binding := f.confirmAt(t, old, worker, taskWorkflowHead)
			facts := report.Facts{Summary: "Reviewed", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}"}
			var accepted report.Receipt
			if state == "closed" {
				accepted = f.reportFor(t, old, binding, worker, facts)
				wantStatus(t, "close the old task's custody", f.call(t, http.MethodPost, "/tasks/owed/release/close", f.daemon,
					map[string]string{"team_run": f.team, "attempt": old}), http.StatusOK)
			}
			removed := wantStatus(t, "remove the owed task", f.call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.daemon,
				map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{joinedTask()}}), http.StatusOK)
			removedID := decodeBody[model.PlanRecord](t, removed).ID
			cancelled := taskSlotIn(t, f.workflow(t), "owed")
			if !cancelled.Cancelled || cancelled.Key != "default/owed" {
				t.Fatalf("the removed task did not retain its cancelled slot: %+v", cancelled)
			}

			path := "/plans/" + uuid.NewString()
			body := map[string]any{"source": "default", "generation": 3, "tasks": []map[string]any{joinedTask(), owed}}
			requireRefused(t, f.call(t, http.MethodPut, path, f.daemon, body), http.StatusBadRequest, "PLAN_INPUT")
			if after, afterPlan := f.workflowWithPlan(t); afterPlan != removedID || !taskSlotIn(t, after, "owed").Cancelled {
				t.Fatalf("refusing re-add before launch end changed the selected workflow: %+v", after)
			}
			wantStatus(t, "record the exact old launch's end", f.call(t, http.MethodPut, "/runs/"+old+"/launches/1/execution", f.daemon,
				report.LaunchExecution{BindingID: binding, TeamRun: f.team, EndedAt: new(time.Now().UTC())}), http.StatusOK)
			wantStatus(t, "re-add the same task after the old launch ended", f.call(t, http.MethodPut, path, f.daemon, body), http.StatusOK)
			after := f.workflow(t)
			open := taskSlotIn(t, after, "owed")
			if open.Key != cancelled.Key || open.Cancelled || !open.Ready || open.Attempt != "" || open.TeamRun != "" ||
				open.ClosedAt != nil || open.ReleaseID != "" || open.ReadinessRevision <= cancelled.ReadinessRevision {
				t.Fatalf("re-add did not reopen the same task as unheld work with a fresh revision: %+v", open)
			}
			if kept := taskAttemptIn(t, after, old); kept.Current || kept.PassStands || len(kept.Launches) != 1 || !kept.Launches[0].Retired {
				t.Fatalf("the cancelled attempt was not retained with a retired launch: %+v", kept)
			}
			requireRefused(t, f.call(t, http.MethodPost, takePath, f.daemon, originalTake), http.StatusConflict, "RUN_REPORT_CONFLICT")
			team := uuid.NewString()
			requireRefused(t, f.call(t, http.MethodPost, takePath, f.daemon, takeTaskBody(team, uuid.NewString(), revision)), http.StatusConflict, "RUN_REPORT_CONFLICT")
			fresh := f.take(t, "owed", team)
			if attempt := taskAttemptIn(t, f.workflow(t), fresh); fresh == old || !attempt.Current || attempt.Previous != old || attempt.TaskKey != cancelled.Key {
				t.Fatalf("new take did not get fresh custody of the same task: %+v", attempt)
			}
			receipt, state := accepted.ID, "accepted"
			if receipt == "" {
				late := decodeBody[report.Receipt](t, wantStatus(t, "the bound old worker's late report still records as history",
					f.submit(t, old, binding, worker, facts), http.StatusOK))
				if late.ID == "" || late.Run != old || late.Status != report.Historical {
					t.Fatalf("old launch's late report = %+v, want a historical receipt for %s", late, old)
				}
				receipt, state = late.ID, "historical"
			}
			var stored string
			if err := f.database.Pool.QueryRow(t.Context(), `select state from workflow_run_reports where issue_key = $1 and id = $2`, f.issue.Key, receipt).Scan(&stored); err != nil || stored != state {
				t.Fatalf("receipt %s was stored as %q, want %q: %v", receipt, stored, state, err)
			}
			final := f.workflow(t)
			if taskSlotIn(t, final, "owed").Attempt != fresh || taskAttemptIn(t, final, old).PassStands {
				t.Fatalf("the old receipt changed current custody or became a standing pass: %+v", final)
			}
		})
	}
}

func TestReaddedTaskWaitsForRoundThatStillOwesItsCancelledAttempt(t *testing.T) {
	f := newTaskSettlementFixture(t, joinedTask(), reviewOfJoin("fail"), reviewOfJoin("owed"), reviewOfJoin("last"))
	join := f.take(t, "join", f.team)
	joiner := f.reportJoin(t, join, taskWorkflowHead, taskWorkflowHead)
	fail, owed, last := f.take(t, "fail", f.team), f.take(t, "owed", f.team), f.take(t, "last", f.team)
	reviewer := f.worker(t, "session-reviewer")
	owedBinding := f.confirmAt(t, owed, reviewer, taskWorkflowHead)
	lastBinding := f.confirmAt(t, last, reviewer, taskWorkflowHead)
	f.reportReview(t, fail, f.confirmAt(t, fail, reviewer, taskWorkflowHead), reviewer, "fail")
	wantStatus(t, "remove one of two outstanding reviews", f.call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.daemon, map[string]any{
		"source": "default", "generation": 2, "tasks": []map[string]any{joinedTask(), reviewOfJoin("fail"), reviewOfJoin("last")},
	}), http.StatusOK)
	wantStatus(t, "record the cancelled review's exact end", f.call(t, http.MethodPut, "/runs/"+owed+"/launches/1/execution", f.daemon,
		report.LaunchExecution{BindingID: owedBinding, TeamRun: f.team, EndedAt: new(time.Now().UTC())}), http.StatusOK)
	before, beforePlan := f.workflowWithPlan(t)
	if len(before.FailureRounds) != 1 || !slices.Contains(before.FailureRounds[0].Members, owed) || !slices.Contains(before.FailureRounds[0].Members, last) {
		t.Fatalf("the fixture did not leave one round with the cancelled reviewer and the live reviewer: %+v", before.FailureRounds)
	}
	path := "/plans/" + uuid.NewString()
	body := map[string]any{"source": "default", "generation": 3, "tasks": []map[string]any{joinedTask(), reviewOfJoin("fail"), reviewOfJoin("owed"), reviewOfJoin("last")}}
	requireRefused(t, f.call(t, http.MethodPut, path, f.daemon, body), http.StatusBadRequest, "PLAN_INPUT")
	if after, afterPlan := f.workflowWithPlan(t); afterPlan != beforePlan || !taskSlotIn(t, after, "owed").Cancelled {
		t.Fatalf("the refused re-add changed the selected workflow: %+v", after)
	}
	f.reportReview(t, last, lastBinding, reviewer, "pass")
	settled := f.workflow(t)
	nextJoin := taskSlotIn(t, settled, "join").Attempt
	if len(settled.FailureRounds) != 0 || nextJoin == "" || nextJoin == join {
		t.Fatalf("the remaining reviewer did not settle the round without the cancelled task: %+v", settled)
	}
	f.reportFor(t, nextJoin, f.confirmAt(t, nextJoin, joiner, taskWorkflowHead), joiner,
		report.Facts{Summary: "Joined the corrected work", Verdict: "pass", Commit: taskWorkflowHead})
	wantStatus(t, "re-add after the round settled", f.call(t, http.MethodPut, path, f.daemon, body), http.StatusOK)
	if fresh := f.take(t, "owed", uuid.NewString()); fresh == owed {
		t.Fatalf("the newly taken task reused cancelled attempt %s", owed)
	}
}
