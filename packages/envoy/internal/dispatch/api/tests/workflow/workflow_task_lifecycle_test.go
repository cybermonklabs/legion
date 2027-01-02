//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestTaskTakenWithoutLaunchCanRetakeAfterInputsChange(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("fail"), apitest.ReviewOfJoin("held"))
	join := f.Take(t, "join", f.Team)
	joiner := f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	produced := *apitest.TaskAttemptIn(t, f.Workflow(t), join).Report
	heldPath := "/tasks/held/take"
	originalRequest := apitest.TakeTaskBody(f.Team, uuid.NewString(), f.Revision(t, "held"))
	held := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take and wait before confirming the held checker",
		f.Call(t, http.MethodPost, heldPath, f.Daemon, originalRequest), http.StatusOK)).Attempt
	apitest.WantStatus(t, "the same team cannot replace its unconfirmed attempt on unchanged inputs",
		f.Call(t, http.MethodPost, heldPath, f.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), f.Revision(t, "held"))), http.StatusConflict)
	fail := f.Take(t, "fail", f.Team)
	reviewer := f.Worker(t, "session-reviewer")
	failure := f.ReportReview(t, fail, f.ConfirmAt(t, fail, reviewer, apitest.TaskWorkflowHead), reviewer, "fail")
	newJoin := f.TaskWorkflowRig.TakeReturned(t, "join", "", produced, []string{failure.ID})
	if current := apitest.TaskSlotIn(t, f.Workflow(t), "join").Attempt; current != newJoin {
		t.Fatalf("the unconfirmed checker held the round open: join is %q, wanted the returned attempt %s", current, newJoin)
	}
	f.ReportFor(t, newJoin, f.ConfirmAt(t, newJoin, joiner, apitest.TaskWorkflowHead), joiner,
		report.Facts{Summary: "Joined the corrected work", Verdict: "pass", Commit: apitest.LifecycleNextHead})
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)

	f.RequireLaunchReady(t, held, false)
	apitest.WantStatus(t, "refuse the launch bound to the old inputs", f.Call(t, http.MethodPut, "/runs/"+held+"/launches/1", f.Daemon, map[string]any{
		"team_run": f.Team, "session": reviewer.Token, "binding_id": uuid.NewString(), "readiness_revision": f.LaunchRevision(t, held),
	}), http.StatusConflict)
	revision := f.Revision(t, "held")
	apitest.WantStatus(t, "another team cannot take the held checker's replacement", f.Call(t, http.MethodPost, heldPath, f.Daemon,
		apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), revision)), http.StatusConflict)
	next := f.Take(t, "held", f.Team)
	if next == held {
		t.Fatalf("the replacement reused immutable attempt %s", held)
	}
	apitest.WantStatus(t, "the old request cannot revive its grant", f.Call(t, http.MethodPost, heldPath, f.Daemon, originalRequest), http.StatusConflict)
	if inputs := apitest.TaskAttemptIn(t, f.Workflow(t), next).Inputs; !slices.Equal(inputs, []workflowstore.AttemptInput{{Attempt: newJoin, Attests: true}}) {
		t.Fatalf("replacement uses %+v, want the new joined attempt %s", inputs, newJoin)
	}
	f.ConfirmAt(t, next, reviewer, apitest.LifecycleNextHead)
}

func TestTaskPlanCancellationSettlesItsLastOwedRoundMember(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("fail"), apitest.ReviewOfJoin("owed"))
	join := f.Take(t, "join", f.Team)
	f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	produced := *apitest.TaskAttemptIn(t, f.Workflow(t), join).Report
	fail, owed := f.Take(t, "fail", f.Team), f.Take(t, "owed", f.Team)
	reviewer := f.Worker(t, "session-reviewer")
	f.ConfirmAt(t, owed, reviewer, apitest.TaskWorkflowHead)
	failure := f.ReportReview(t, fail, f.ConfirmAt(t, fail, reviewer, apitest.TaskWorkflowHead), reviewer, "fail")
	if rounds := f.Workflow(t).FailureRounds; len(rounds) != 1 || !slices.Contains(rounds[0].Members, owed) {
		t.Fatalf("the first failure did not leave the confirmed review owed: %+v", rounds)
	}

	plan := map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("fail")}}
	apitest.WantStatus(t, "select the plan that removes the owed reviewer", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, plan), http.StatusOK)
	next := f.TaskWorkflowRig.TakeReturned(t, "join", "", produced, []string{failure.ID})
	after := f.Workflow(t)
	if apitest.TaskSlotIn(t, after, "join").Attempt != next || len(after.FailureRounds) != 0 || len(after.Attempts) != 4 {
		t.Fatalf("after cancellation the holder's return did not finish the round and reopen exactly once: %+v", after)
	}
	if skipped := apitest.TaskAttemptIn(t, after, owed); skipped.Report != nil || skipped.PassStands || skipped.Current {
		t.Fatalf("the cancelled member left a current pass: %+v", skipped)
	}
	if findings := apitest.TaskAttemptIn(t, after, next).Findings; !slices.Equal(findings, []string{failure.ID}) {
		t.Fatalf("the replacement got %+v, want only the real failure receipt %s", findings, failure.ID)
	}
}

func TestTaskReviewCannotConfirmAtHeadOlderThanItsReportedContribution(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"))
	recordCurrentPullProof := func(revision string) {
		t.Helper()
		apitest.SeedExec(t, f.Database, "record the pull's verified repository at its exact head", `
			update pull_request_heads set attribution_complete = true,
				verified_head_repository = repo, verified_repository_head_sha = head_sha,
				verified_repository_event_at = event_at, verified_repository_pull_repository_id = pull_repository_id,
				verified_repository_pull_request_id = pull_request_id
			where repo = $1 and number = $2 and issue_key = $3 and head_sha = $4`,
			apitest.SettlementRepo, apitest.SettlementPull, f.Issue.Key, revision)
		head, err := workflowstore.ReadTaskPullHead(t.Context(), f.Database.Pool, apitest.SettlementRepo, apitest.SettlementPull)
		if err != nil || head.Head != revision || head.InRepository == nil || !*head.InRepository ||
			!head.AttributionComplete || !head.Identified() {
			t.Fatalf("the fixture did not record the identified same-repository pull at %s: %+v (%v)", revision, head, err)
		}
	}
	recordCurrentPullProof(apitest.TaskWorkflowHead)
	join := f.Take(t, "join", f.Team)
	f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.LifecycleNextHead)
	attempt := f.Take(t, "review", f.Team)
	worker := f.Worker(t, "session-reviewer")
	body := map[string]any{
		"team_run": f.Team, "session": worker.Token, "binding_id": uuid.NewString(), "agent_key": worker.Token,
		"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull, "readiness_revision": f.LaunchRevision(t, attempt),
	}
	path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
	apitest.WantStatus(t, "refuse the pull request's old recorded head while the contribution is already newer",
		f.Call(t, http.MethodPut, path, f.Daemon, body), http.StatusConflict)
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.LifecycleNextHead, "open", f.Issue.Key)
	body["readiness_revision"] = f.LaunchRevision(t, attempt)
	apitest.WantStatus(t, "refuse the new head until its repository is verified",
		f.Call(t, http.MethodPut, path, f.Daemon, body), http.StatusConflict)
	recordCurrentPullProof(apitest.LifecycleNextHead)
	body["readiness_revision"] = f.LaunchRevision(t, attempt)
	answer := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the same attempt after the pull request catches up",
		f.Call(t, http.MethodPut, path, f.Daemon, body), http.StatusOK))
	if answer.Placement == nil || answer.Placement.Revision != apitest.LifecycleNextHead {
		t.Fatalf("confirmation %+v did not bind the contribution's head %s", answer, apitest.LifecycleNextHead)
	}
	facts := report.Facts{Summary: "Review done", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	binding := body["binding_id"].(string)
	apitest.RequireRefused(t, f.Submit(t, attempt, uuid.NewString(), worker, facts), http.StatusConflict, "RUN_REPORT_CONFLICT")
	apitest.RequireRefused(t, f.Submit(t, attempt, binding, f.Worker(t, "other-reviewer"), facts), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	apitest.RequireRefused(t, f.Submit(t, attempt, binding, worker, facts), http.StatusBadRequest, "RUN_REPORT_INPUT")
	if rejected := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); rejected.Report != nil {
		t.Fatalf("the wrong revision left a report: %+v", rejected.Report)
	}

	corrected := facts
	corrected.Commit = apitest.LifecycleNextHead
	receipt := f.ReportFor(t, attempt, binding, worker, corrected)
	replay := f.ReportFor(t, attempt, binding, worker, corrected)
	if replay.ID != receipt.ID {
		t.Fatalf("the corrected report replay returned receipt %q, want %q", replay.ID, receipt.ID)
	}
	apitest.RequireRefused(t, f.Submit(t, attempt, binding, worker, facts), http.StatusConflict, "RUN_REPORT_CONFLICT")
	if after := apitest.TaskAttemptIn(t, f.Workflow(t), attempt); !after.PassStands || after.Report == nil || after.Report.Commit != apitest.LifecycleNextHead {
		t.Fatalf("the pass on the reported contribution did not stand: %+v", after)
	}
}

func TestTaskReleasedDuringFailureRoundRetakeIncludesExactFindings(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("fail"), apitest.ReviewOfJoin("owed"))
	join := f.Take(t, "join", f.Team)
	worker := f.Worker(t, "session-joiner")
	joinBinding := f.ConfirmAt(t, join, worker, apitest.TaskWorkflowHead)
	f.ReportFor(t, join, joinBinding, worker, report.Facts{Summary: "Joined work", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
	fail, owed := f.Take(t, "fail", f.Team), f.Take(t, "owed", f.Team)
	reviewer := f.Worker(t, "session-reviewer")
	owedBinding := f.ConfirmAt(t, owed, reviewer, apitest.TaskWorkflowHead)
	failure := f.ReportReview(t, fail, f.ConfirmAt(t, fail, reviewer, apitest.TaskWorkflowHead), reviewer, "fail")
	close := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close custody before the other review arrives",
		f.Call(t, http.MethodPost, "/tasks/join/release/close", f.Daemon, map[string]string{"team_run": f.Team, "attempt": join}), http.StatusOK))
	if close.ReleaseID == "" || !slices.Equal(close.Launches, []workflowstore.LaunchEnd{{Attempt: join, Number: 1}}) {
		t.Fatalf("close reply has wrong release proof: %+v", close)
	}
	finding := f.ReportReview(t, owed, owedBinding, reviewer, "fail")
	between := f.Workflow(t)
	if len(between.FailureRounds) != 0 || apitest.TaskSlotIn(t, between, "join").Attempt != join || len(between.Attempts) != 3 {
		t.Fatalf("finishing a round opened a new attempt during release: %+v", between)
	}
	apitest.WantStatus(t, "open after the closed task's launch ends", f.Call(t, http.MethodPost, "/tasks/join/release/open", f.Daemon, map[string]any{
		"team_run": f.Team, "release_id": close.ReleaseID, "ended": []workflowstore.LaunchEnd{
			{Attempt: join, Number: 1, BindingID: joinBinding},
		},
	}), http.StatusOK)
	newTeam := uuid.NewString()
	next := f.Take(t, "join", newTeam)
	if next == join {
		t.Fatalf("retake restored the released attempt %s", join)
	}
	want := []string{failure.ID, finding.ID}
	slices.Sort(want)
	got := apitest.TaskAttemptIn(t, f.Workflow(t), next).Findings
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("retake received findings %v, want exactly the two round receipts %v", got, want)
	}
}

func TestReleasedCheckerCanRetakeTheFrozenRoundWithoutReopeningItsInput(t *testing.T) {
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("fail"), apitest.ReviewOfJoin("owed"), apitest.ReviewOfJoin("new"))
	join := f.Take(t, "join", f.Team)
	f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	produced := *apitest.TaskAttemptIn(t, f.Workflow(t), join).Report
	fail, owed := f.Take(t, "fail", f.Team), f.Take(t, "owed", f.Team)
	tester := f.Worker(t, "session-first-check")
	reviewer := f.Worker(t, "session-owed-reviewer")
	owedBinding := f.ConfirmAt(t, owed, reviewer, apitest.TaskWorkflowHead)
	first := f.ReportReview(t, fail, f.ConfirmAt(t, fail, tester, apitest.TaskWorkflowHead), tester, "fail")

	closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the frozen reviewer",
		f.Call(t, http.MethodPost, "/tasks/owed/release/close", f.Daemon,
			map[string]string{"team_run": f.Team, "attempt": owed}), http.StatusOK))
	apitest.WantStatus(t, "release the frozen reviewer after its launch ends", f.Call(t, http.MethodPost, "/tasks/owed/release/open", f.Daemon,
		map[string]any{"team_run": f.Team, "release_id": closed.ReleaseID,
			"ended": []workflowstore.LaunchEnd{{Attempt: owed, Number: 1, BindingID: owedBinding}}}), http.StatusOK)
	between := f.Workflow(t)
	if current := apitest.TaskSlotIn(t, between, "join").Attempt; current != join || len(between.FailureRounds) != 1 {
		t.Fatalf("release reopened %s as %s or cleared its frozen round: %+v", join, current, between.FailureRounds)
	}
	if apitest.TaskSlotIn(t, between, "new").Ready {
		t.Fatal("a check that was not frozen became ready")
	}

	replacement := f.Take(t, "owed", f.Team)
	if replacement == owed {
		t.Fatalf("retake reused released attempt %s", owed)
	}
	if inputs := apitest.TaskAttemptIn(t, f.Workflow(t), replacement).Inputs; !slices.Equal(inputs, []workflowstore.AttemptInput{{Attempt: join, Attests: true}}) {
		t.Fatalf("retake used inputs %+v, want the frozen input %s", inputs, join)
	}
	second := f.ReportReview(t, replacement, f.ConfirmAt(t, replacement, reviewer, apitest.TaskWorkflowHead), reviewer, "fail")
	want := []string{first.ID, second.ID}
	slices.Sort(want)
	next := f.TaskWorkflowRig.TakeReturned(t, "join", "", produced, want)
	after := f.Workflow(t)
	if apitest.TaskSlotIn(t, after, "join").Attempt != next || len(after.FailureRounds) != 0 {
		t.Fatalf("the holder's return after the replacement report did not finish the frozen round: next %q, rounds %+v", next, after.FailureRounds)
	}
	if findings := apitest.TaskAttemptIn(t, after, next).Findings; !slices.Contains(findings, first.ID) ||
		!slices.Contains(findings, second.ID) || len(findings) != 2 {
		t.Fatalf("new attempt findings = %v, want exactly %s and %s", findings, first.ID, second.ID)
	}
}

func TestTaskConfirmedLaunchCanReceiveNoticeAfterInputReopens(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("fail"),
		map[string]any{"id": "notice", "role": "reviewer", "needs": []string{"join"}}, apitest.ReviewOfJoin("unconfirmed"))
	join := f.Take(t, "join", f.Team)
	f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	produced := *apitest.TaskAttemptIn(t, f.Workflow(t), join).Report
	notice, fail, unconfirmed := f.Take(t, "notice", f.Team), f.Take(t, "fail", f.Team), f.Take(t, "unconfirmed", f.Team)
	worker := f.Worker(t, "session-reviewer")
	other := f.Worker(t, "session-other")
	binding := f.ConfirmAt(t, notice, worker, apitest.TaskWorkflowHead)
	query := "/runs/" + notice + "/launches/1?task=notice"
	apitest.WantStatus(t, "the bound launch can receive a message", f.Call(t, http.MethodGet, query, worker, nil), http.StatusOK)
	failure := f.ReportReview(t, fail, f.ConfirmAt(t, fail, other, apitest.TaskWorkflowHead), other, "fail")
	returned := f.TaskWorkflowRig.TakeReturned(t, "join", "", produced, []string{failure.ID})
	if current := apitest.TaskSlotIn(t, f.Workflow(t), "join").Attempt; current != returned {
		t.Fatalf("the holder's return did not reopen the input while its dependent was running: got %q, want %s", current, returned)
	}
	apitest.WantStatus(t, "refuse to start a new launch on the changed input", f.Call(t, http.MethodPut,
		"/runs/"+unconfirmed+"/launches/1", f.Daemon, map[string]any{
			"team_run": f.Team, "session": other.Token, "binding_id": uuid.NewString(), "readiness_revision": f.LaunchRevision(t, unconfirmed),
		}), http.StatusConflict)
	begin := f.RequestFor(t, http.MethodGet, query, f.Daemon, nil)
	begin.Header.Set("X-Dispatch-Task-Session", worker.Token)
	begin.Header.Set("X-Dispatch-Task-Team", f.Team)
	begin.Header.Set("X-Dispatch-Task-Binding", binding)
	apitest.WantStatus(t, "the old inputs still prevent a delegated task delivery", f.Serve(begin), http.StatusConflict)
	apitest.WantStatus(t, "the bound session can receive a notice about its changed input", f.Call(t, http.MethodGet, query, worker, nil), http.StatusOK)
	apitest.WantStatus(t, "the other session cannot receive the notice", f.Call(t, http.MethodGet, query, other, nil), http.StatusForbidden)
	apitest.WantStatus(t, "close the notice task", f.Call(t, http.MethodPost, "/tasks/notice/release/close", f.Daemon,
		map[string]string{"team_run": f.Team, "attempt": notice}), http.StatusOK)
	apitest.WantStatus(t, "a closed task cannot receive the notice", f.Call(t, http.MethodGet, query, worker, nil), http.StatusConflict)
}

func TestOrdinaryClaimPlanRevisionsAreVisibleButNeverSelected(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	person := testserver.TourPerson("alice")
	personSession := func(session string) testserver.TourCaller {
		credential := testserver.NewBrokerCaller(t)
		answer := apitest.PersonScopedTokenAnswer(credential.Jkt)
		answer.Session, answer.Scope = session, model.ScopePerson
		rig.BrokerSays(session, answer)
		return testserver.TourCaller{Broker: credential, Token: session}
	}
	holder, other := personSession("claim-plan-holder"), personSession("claim-plan-other")
	planID := uuid.NewString()
	path := claimPlanPath
	needs := []string{"design", "prepare"}
	body := func(base int, tasks ...map[string]any) map[string]any {
		return map[string]any{"id": planID, "previous_version": base, "version": base + 1, "tasks": tasks}
	}
	task := func(id string, needs []string, steps ...string) map[string]any {
		return map[string]any{"id": id, "needs": needs, "steps": steps}
	}
	design := task("design", []string{}, "reviewer")
	prepare := task("prepare", []string{}, "planner")
	join := task("join", needs, "implementer", "tester")
	first := body(0, design, prepare, join)
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, holder, first), http.StatusForbidden, "STEP_WRITER", "ordinary claim")
	apitest.WantStatus(t, "take the ordinary claim", rig.Call(t, http.MethodPut, "/claim", holder, map[string]any{}), http.StatusOK)
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, other, first), http.StatusForbidden, "STEP_WRITER")
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, person, first), http.StatusForbidden, "STEP_WRITER")
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, rig.Daemon, first), http.StatusForbidden, "STEP_WRITER")
	apitest.WantStatus(t, "register the claim holder's plan", rig.Call(t, http.MethodPut, path, holder, first), http.StatusOK)
	checkReaders := func(version int, steps ...string) {
		t.Helper()
		v1 := apitest.ReadSteps(t, rig.Handler, rig.Issue.Key)
		v2 := apitest.DecodeBody[struct {
			ClaimTasks []model.StepTask `json:"claim_tasks"`
		}](t, apitest.WantStatus(t, "read the claim plan alongside the runs",
			rig.Call(t, http.MethodGet, "/runs", person, nil), http.StatusOK))
		if len(v1.Tasks) != 0 {
			t.Fatalf("claim plan entered the v1 workflow task roster: %+v", v1.Tasks)
		}
		for _, tasks := range [][]model.StepTask{v1.ClaimTasks, v2.ClaimTasks} {
			if len(tasks) != 3 || tasks[0].Task != "design" || tasks[1].Task != "prepare" || tasks[2].Task != "join" {
				t.Fatalf("reader changed the planned task order: %+v", tasks)
			}
			joined := tasks[2]
			if joined.ClaimPlan == nil || joined.ClaimPlan.ID != planID || joined.ClaimPlan.Version != version || joined.Document != nil {
				t.Fatalf("readback lacks the document-free claim plan revision: %+v", joined)
			}
			if joined.Needs == nil || !slices.Equal(*joined.Needs, needs) || len(joined.Steps) != 0 || len(joined.Planned) != len(steps) {
				t.Fatalf("join did not keep the planned edges and unstarted steps: %+v", joined)
			}
			for i, step := range joined.Planned {
				if step.Name != steps[i] || step.Step != i+1 || step.State != "not started" {
					t.Fatalf("planned step %d: %+v, wanted unstarted %s", i+1, step, steps[i])
				}
			}
		}
	}
	checkReaders(1, "implementer", "tester")
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, holder, first), http.StatusConflict, "RUN_REPORT_CONFLICT", "current version")
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, holder,
		body(1, design, prepare, task("join", []string{"missing"}, "tester"))), http.StatusBadRequest, "PLAN_INPUT")
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, holder,
		body(1, task("design", []string{"join"}, "reviewer"), prepare, join)), http.StatusBadRequest, "PLAN_INPUT")
	checkReaders(1, "implementer", "tester")
	second := body(1, design, prepare, task("join", needs, "reviewer", "tester"))
	apitest.WantStatus(t, "revise over the current version", rig.Call(t, http.MethodPut, path, holder, second), http.StatusOK)
	checkReaders(2, "reviewer", "tester")
	read := rig.RequestFor(t, http.MethodGet, "", person, nil)
	read.URL.RawQuery = "include=timeline,progress"
	issue := apitest.DecodeBody[struct {
		Progress *model.IssueProgressV2
		Timeline *struct{ Tasks []struct{ Key string } }
	}](t, apitest.WantStatus(t, "read the timeline and progress", rig.Serve(read), http.StatusOK))
	if issue.Timeline == nil || len(issue.Timeline.Tasks) != 3 || issue.Progress == nil || issue.Progress.Tasks != nil ||
		issue.Progress.ClaimSteps == nil || *issue.Progress.ClaimSteps != (model.ProgressCount{Total: 4}) {
		t.Fatalf("expected the claim timeline and claim progress beside unchanged spec progress: %+v", issue)
	}
	apitest.WantStatus(t, "release the original claim", rig.Call(t, http.MethodDelete, "/claim", holder, map[string]any{}), http.StatusOK)
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, holder, body(2, design, prepare, join)), http.StatusForbidden, "STEP_WRITER", "ordinary claim")
	apitest.WantStatus(t, "make the issue available to Legion", rig.Call(t, http.MethodPatch, "", person,
		map[string]any{"labels_add": []string{"legion"}, "status": "in_progress"}), http.StatusOK)
	drift := apitest.DecodeBody[struct {
		Plan     *model.PlanRecord
		Attempts []report.TaskAttempt
	}](t, apitest.WantStatus(t, "read the runnable workflow after admission",
		rig.Call(t, http.MethodGet, "/workflow", person, nil), http.StatusOK))
	if drift.Plan != nil || len(drift.Attempts) != 0 {
		t.Fatalf("the claim plan became runnable after admission: %+v", drift)
	}
	rig.SetPlan(t, apitest.JoinedTask())
	apitest.WantStatus(t, "take an ordinary claim on the issue that now has a Legion plan",
		rig.Call(t, http.MethodPut, "/claim", other, map[string]any{}), http.StatusOK)
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, other, body(2, design, prepare, join)), http.StatusForbidden, "STEP_WRITER", "Legion plan")
	selected := apitest.ReadSteps(t, rig.Handler, rig.Issue.Key)
	if len(selected.Tasks) != 1 || selected.Tasks[0].Task != "join" || len(selected.Tasks[0].Planned) != 0 {
		t.Fatalf("claim plan shadowed the Legion plan: %+v", selected)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from events e join event_delivery_state d on d.id = e.id
		where e.issue_key = $1 and e.type = 'issue.claim_plan_changed' and not e.notify and d.published_at is not null
		and e.payload = '{}'::jsonb and actor->>'id' = $2`, rig.Issue.Key, holder.Token); got != 2 {
		t.Fatalf("the claim holder's two writes stored %d quiet claim plan events, want 2", got)
	}
}

func TestClaimPlanRejectsRunFields(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"attempts", "attempt"} {
		t.Run(field, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			holder := rig.Worker(t, "claim-plan-holder")
			apitest.WantStatus(t, "take the ordinary claim", rig.Call(t, http.MethodPut, "/claim", holder, map[string]any{}), http.StatusOK)
			task := map[string]any{"id": "work", "steps": []string{"tester"}}
			input := map[string]any{"id": uuid.NewString(), "previous_version": 0, "version": 1, "tasks": []any{task}}
			if field == "attempts" {
				input[field] = []map[string]any{{"id": "forged"}}
			} else {
				task[field] = 1
			}
			apitest.RequireRefused(t, rig.Call(t, http.MethodPut, claimPlanPath, holder, input), http.StatusBadRequest, "PLAN_INPUT", field)
		})
	}
}

func TestClaimPlanDoesNotAdoptOrReorderEarlierRuns(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	first, second := uuid.NewString(), uuid.NewString()
	rig.WriteStep(t, rig.Issue, first, apitest.TourTaskStart("alpha", 1))
	rig.WriteStep(t, rig.Issue, second, apitest.WithFields(apitest.TourTaskStart("beta", 2),
		map[string]any{"started_at": apitest.StepStart.Add(time.Minute)}))
	type tasksPage struct{ Items []model.StepTask }
	readTasks := func(t *testing.T) []model.StepTask {
		t.Helper()
		return apitest.DecodeBody[tasksPage](t, apitest.WantStatus(t, "read plan tasks",
			rig.Call(t, http.MethodGet, "/step-tasks", testserver.TourPerson("alice"), nil), http.StatusOK)).Items
	}
	before := readTasks(t)
	if len(before) != 2 || before[0].Task != "alpha" || before[1].Task != "beta" {
		t.Fatalf("expected two earlier run groups in order, got %+v", before)
	}

	cut := apitest.DatabaseCut(t, rig.Database)
	holder := rig.Worker(t, "new-plan-holder")
	apitest.WantStatus(t, "take the ordinary claim", rig.Call(t, http.MethodPut, "/claim", holder, map[string]any{}), http.StatusOK)
	write := map[string]any{"id": uuid.NewString(), "previous_version": 0, "version": 1,
		"tasks": []map[string]any{{"id": "beta", "steps": []string{"tester"}}, {"id": "alpha", "steps": []string{"reviewer"}, "needs": []string{"beta"}}}}
	apitest.WantStatus(t, "record the new holder's plan", rig.Call(t, http.MethodPut, claimPlanPath, holder, write), http.StatusOK)

	after := readTasks(t)
	if len(after) != 2 || after[0].Task != "alpha" || after[1].Task != "beta" ||
		after[0].ClaimPlan != nil || after[1].ClaimPlan != nil {
		t.Fatalf("the released step-tasks reader needs one row per historical slug: %+v", after)
	}
	read := apitest.DecodeBody[struct {
		ClaimTasks []model.StepTask   `json:"claim_tasks"`
		Runs       []model.StepRecord `json:"runs"`
	}](t, apitest.WantStatus(t, "read the complete runs and claim outline",
		rig.Call(t, http.MethodGet, "/runs", testserver.TourPerson("alice"), nil), http.StatusOK))
	if len(read.ClaimTasks) != 2 || read.ClaimTasks[0].Task != "beta" || read.ClaimTasks[1].Task != "alpha" ||
		read.ClaimTasks[0].ClaimPlan == nil || read.ClaimTasks[1].ClaimPlan == nil ||
		len(read.ClaimTasks[0].Steps) != 0 || len(read.ClaimTasks[1].Steps) != 0 {
		t.Errorf("runs read did not preserve the separate claim plan order: %+v", read.ClaimTasks)
	}
	if len(read.Runs) != 2 || read.Runs[0].ID != first || read.Runs[1].ID != second {
		t.Errorf("claim plan changed the runs read: %+v", read.Runs)
	}
	pastRequest := rig.RequestFor(t, http.MethodGet, "/runs", testserver.TourPerson("alice"), nil)
	pastRequest.URL.RawQuery = url.Values{"as_of": {cut.String()}}.Encode()
	past := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "read runs from before the claim plan",
		rig.Serve(pastRequest), http.StatusOK))
	if _, found := past["claim_tasks"]; found {
		t.Errorf("past response held the current claim plan: %+v", past["claim_tasks"])
	}
	var planned, historical []string
	v1 := apitest.ReadSteps(t, rig.Handler, rig.Issue.Key)
	for _, task := range v1.ClaimTasks {
		if task.ClaimPlan == nil || len(task.Steps) != 0 {
			t.Errorf("claim task %s should carry its own outline and no earlier runs: %+v", task.Task, task)
		}
		planned = append(planned, task.Task)
	}
	for _, task := range v1.Tasks {
		if task.ClaimPlan != nil {
			t.Errorf("claim plan entered the v1 workflow task roster: %+v", task)
		}
		if len(task.Steps) != 1 {
			t.Fatalf("earlier task %s has %d runs, want 1", task.Task, len(task.Steps))
		}
		historical = append(historical, task.Task+"/"+task.Steps[0].ID)
	}
	if !slices.Equal(planned, []string{"beta", "alpha"}) || !slices.Equal(historical, []string{"alpha/" + first, "beta/" + second}) {
		t.Errorf("claim plan tasks %v and earlier runs %v: want plan order beta, alpha and the original runs in alpha, beta order", planned, historical)
	}
	runs := apitest.DecodeBody[struct{ Items []model.StepRecord }](t,
		apitest.WantStatus(t, "read only runs", rig.Call(t, http.MethodGet, "/steps", testserver.TourPerson("alice"), nil), http.StatusOK))
	if len(runs.Items) != 2 || runs.Items[0].ID != first || runs.Items[1].ID != second {
		t.Fatalf("the flat run read changed its order: %+v", runs.Items)
	}
}

func TestClaimPlanAndStepsNeedTheReadersProjectAccess(t *testing.T) {
	t.Parallel()
	roles := new(storetest.RequestRoles)
	tour := testserver.NewRouteTourServing(t, testserver.BesideRequests(t, func() *storetest.RequestRoles { return roles }, storetest.Request, api.RegisterForTest))
	rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: tour.Issue(t)}
	person := testserver.TourPerson("alice")
	holder := rig.Worker(t, "private-plan-holder")
	apitest.WantStatus(t, "take the ordinary claim", rig.Call(t, http.MethodPut, "/claim", holder, map[string]any{}), http.StatusOK)
	testserver.MakeDependencyNoticeProjectPrivate(t, rig.RouteTour, core.LegionProjectOfForTest(rig.Issue.Key))
	input := map[string]any{"id": uuid.NewString(), "previous_version": 0, "version": 1,
		"tasks": []map[string]any{{"id": "hidden-work", "steps": []string{"tester"}}}}
	apitest.WantStatus(t, "write a plan in the private project",
		rig.Call(t, http.MethodPut, claimPlanPath, holder, input), http.StatusOK)
	storetest.TurnRowSecurityOn(t, rig.Database)
	const statePath = "/claim-steps/hidden-work/state"
	change := map[string]string{"action": "done", "step": "tester"}
	roles = new(storetest.RequestRoles)
	apitest.WantStatus(t, "the claim holder can complete a step in its private project",
		rig.Call(t, http.MethodPut, statePath, holder, change), http.StatusOK)
	roles.Require(t, "record a claim step", store.RequestRole)
	read := apitest.DecodeBody[struct {
		ClaimTasks []model.StepTask `json:"claim_tasks"`
	}](t, apitest.WantStatus(t, "the reader with access sees the completed step", rig.Call(t, http.MethodGet, "/step-tasks", person, nil), http.StatusOK))
	if len(read.ClaimTasks) != 1 || read.ClaimTasks[0].Task != "hidden-work" ||
		len(read.ClaimTasks[0].ClaimSteps) != 1 || read.ClaimTasks[0].ClaimSteps[0].State != model.ClaimStepDone {
		t.Fatalf("the reader with project access did not see the completed claim step: %+v", read.ClaimTasks)
	}
	events := apitest.DecodeBody[struct{ Items []apitest.FeedEvent }](t,
		apitest.WantStatus(t, "the reader with access sees its events", rig.Call(t, http.MethodGet, "/events", person, nil), http.StatusOK))
	kinds := []string{model.IssueClaimPlanChangedEventType, model.IssueClaimStepChangedEventType}
	for _, kind := range kinds {
		if !slices.ContainsFunc(events.Items, func(e apitest.FeedEvent) bool { return e.Type == kind }) {
			t.Fatalf("the private issue's member did not see its %s event: %+v", kind, events.Items)
		}
		if quiet := apitest.CountRows(t, rig.Database, `select count(*) from events
			where issue_key = $1 and type = $2 and not notify`, rig.Issue.Key, kind); quiet != 1 {
			t.Fatalf("the issue should have one quiet %s event, got %d", kind, quiet)
		}
	}
	other := testserver.TourPerson("bob")
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, claimPlanPath, other, input), http.StatusNotFound, "ISSUE_NOT_FOUND")
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, statePath, other, change), http.StatusNotFound, "ISSUE_NOT_FOUND")
	for _, path := range []string{"/step-tasks", "/steps", "/runs", "/events", "?include=timeline,progress"} {
		apitest.RequireRefused(t, rig.Call(t, http.MethodGet, path, other, nil), http.StatusNotFound, "ISSUE_NOT_FOUND")
	}
	const globalPath = "/api/v2/events?after=0"
	global := func(login string) []apitest.FeedEvent {
		return apitest.DecodeBody[core.LogPage[apitest.FeedEvent]](t, apitest.WantStatus(t, "read the global events",
			apitest.DispatchRequest(t, rig.Handler, http.MethodGet, globalPath, nil, login), http.StatusOK)).Items
	}
	for _, kind := range kinds {
		hasEvent := func(events []apitest.FeedEvent) bool {
			return slices.ContainsFunc(events, func(event apitest.FeedEvent) bool {
				return event.Type == kind && event.IssueKey != nil && *event.IssueKey == rig.Issue.Key
			})
		}
		apitest.AwaitHorizonRead(t, rig.Database, globalPath, func() []apitest.FeedEvent { return global("alice") }, hasEvent,
			func([]apitest.FeedEvent) string {
				return "the private issue's " + kind + " event did not reach its member"
			})
		if hasEvent(global("bob")) {
			t.Fatalf("the global feed disclosed a private issue's %s event", kind)
		}
	}
}

func TestSelectedTaskPlanCannotBeReplacedByPositionalPlan(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask())
	current := f.Take(t, "join", f.Team)
	worker := f.Worker(t, "session-joiner")
	binding := f.ConfirmAt(t, current, worker, apitest.TaskWorkflowHead)
	_, selected := f.WorkflowWithPlan(t)
	legacy := testserver.TourBearer("agent-token")
	body := apitest.DefaultPlanBody(apitest.DaemonSessionOf(core.LegionProjectOfForTest(f.Issue.Key)), 2)

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			id := uuid.NewString()
			path := "/api/" + version + "/issues/" + f.Issue.Key + "/plans/" + id
			send := func(caller testserver.TourCaller) {
				t.Helper()
				response := f.Serve(f.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: path}}), testserver.TourRequest{As: caller, Body: body}, ""))
				if caller.Broker == nil {
					apitest.RequireRefused(t, response, http.StatusForbidden, "STEP_WRITER")
				} else {
					apitest.RequireRefused(t, response, http.StatusBadRequest, "PLAN_INPUT")
				}
			}
			send(legacy)
			send(f.Daemon)
			if _, found, err := workflowstore.PlanOfIssue(t.Context(), f.Database.Pool, f.Issue.Key, id); err != nil || found {
				t.Fatalf("refused plan %s was stored (found=%t): %v", id, found, err)
			}
		})
	}
	after, afterPlan := f.WorkflowWithPlan(t)
	if afterPlan != selected || apitest.TaskSlotIn(t, after, "join").Attempt != current || !apitest.TaskAttemptIn(t, after, current).Current {
		t.Fatalf("a positional refusal changed the selected plan or in-flight custody: %+v", after)
	}
	f.ReportFor(t, current, binding, worker, report.Facts{Summary: "Reported after refusal", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
	removed := map[string]any{"source": "default", "generation": 3, "tasks": []map[string]any{{"id": "next", "role": "reviewer"}}}
	apitest.RequireRefused(t, f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, removed), http.StatusBadRequest, "PLAN_INPUT")
	if after, afterPlan := f.WorkflowWithPlan(t); afterPlan != selected || apitest.TaskAttemptIn(t, after, current).Report == nil {
		t.Fatalf("removing the producer without an archive changed the plan (%s) or lost its report: %+v", afterPlan, after)
	}
}

func TestTaskFieldsWithoutRoleRequireProvenPlanDaemon(t *testing.T) {
	f := testserver.NewTaskWorkflowRig(t)
	path := "/plans/" + uuid.NewString()
	unproven := testserver.TourBearer("agent-token")
	project := core.LegionProjectOfForTest(f.Issue.Key)
	apitest.WantStatus(t, "the shared token can record a positional plan", f.Call(t, http.MethodPut, path, unproven,
		apitest.DefaultPlanBody(apitest.DaemonSessionOf(project), 1)), http.StatusOK)
	body := apitest.WithFields(apitest.DefaultPlanBody(apitest.DaemonSessionOf(project), 2), map[string]any{
		"tasks": []map[string]any{{"id": "default", "attests": []string{}}},
	})
	path = "/plans/" + uuid.NewString()
	apitest.RequireRefused(t, f.Call(t, http.MethodPut, path, unproven, body), http.StatusForbidden, "STEP_WRITER")
	apitest.RequireRefused(t, f.Call(t, http.MethodPut, path, f.Daemon, body), http.StatusBadRequest, "PLAN_INPUT")
}

func TestOwnerPlanGroupSurvivesTheMountedWorkflowRead(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskWorkflowRig(t)
	doc := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", ":::plan_task{#build}\nBuild the change.\n:::\n")
	id := uuid.NewString()
	body := map[string]any{
		"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1,
		"plan_group": "owner", "tasks": []map[string]any{{"id": "build", "role": "implementer", "merges": false}},
	}
	type planFields struct {
		ID    string `json:"id"`
		Group string `json:"plan_group"`
	}
	written := apitest.DecodeBody[planFields](t, apitest.WantStatus(t, "select the owner's task plan",
		f.Call(t, http.MethodPut, "/plans/"+id, f.Daemon, body), http.StatusOK))
	if written.ID != id || written.Group != "owner" {
		t.Errorf("plan write returned ID %q and plan_group %q, want %q and owner", written.ID, written.Group, id)
	}
	snapshot := apitest.DecodeBody[struct {
		Issue string      `json:"issue"`
		Plan  *planFields `json:"plan"`
	}](t, apitest.WantStatus(t, "read the selected plan as a person",
		f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if snapshot.Issue != f.Issue.Key || snapshot.Plan == nil || snapshot.Plan.ID != id || snapshot.Plan.Group != "owner" {
		t.Fatalf("workflow did not return the selected owner-group plan %s of %s: %+v", id, f.Issue.Key, snapshot.Plan)
	}
}

func TestTheDaemonsDefaultPlanPassesOverAnOwnerPlanThatStartedNoWork(t *testing.T) {
	t.Parallel()
	type planFields struct {
		Source  string `json:"source"`
		Group   string `json:"plan_group"`
		Version *int   `json:"version"`
		Tasks   []struct {
			ID      string `json:"id"`
			BlockID string `json:"block_id"`
		} `json:"tasks"`
	}
	for _, arm := range []struct {
		name, group, source string
		named               int
		started, stepped    bool
		laterOwner          bool
	}{
		{name: "default", group: "default", source: "default", named: 1},
		{name: "owner", group: "owner", source: "owner", named: 1},
		{name: "started", group: "default", source: "owner", named: 1, started: true},
		{name: "stepped", group: "default", source: "owner", named: 1, stepped: true},
		{name: "another version", group: "default", source: "owner", named: 2},
		{name: "no version", group: "default", source: "owner"},
		{name: "another generation", group: "default", source: "owner", named: 1, laterOwner: true},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskWorkflowRig(t)
			doc := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", ":::plan_task{#build}\nBuild the change.\n:::\n")
			path := "/plans/" + uuid.NewString()
			ownerGeneration, defaultPath := 1, path
			if arm.laterOwner {
				ownerGeneration, defaultPath = 2, "/plans/"+uuid.NewString()
			}
			owner := apitest.DecodeBody[planFields](t, apitest.WantStatus(t, "select the owner's plan before the default steps",
				f.Call(t, http.MethodPut, path, f.Daemon, map[string]any{
					"source": "owner", "generation": ownerGeneration, "artifact_id": doc.ID, "version": 1,
					"plan_group": "owner", "tasks": []map[string]any{{"id": "build", "role": "implementer", "merges": false}},
				}), http.StatusOK))
			if arm.started {
				if len(owner.Tasks) != 1 || owner.Tasks[0].BlockID == "" {
					t.Fatalf("the owner's plan holds the tasks %+v, want build with its block", owner.Tasks)
				}
				apitest.WantStatus(t, "take the owner's task", f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(owner.Tasks[0].BlockID)+"/take", f.Daemon,
					apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), f.Revision(t, "build"))), http.StatusOK)
			}
			if arm.stepped {
				f.WriteStep(t, f.Issue, uuid.NewString(), apitest.TourStepStart())
			}
			body := map[string]any{"source": "default", "generation": 1, "plan_group": arm.group, "tasks": []map[string]any{apitest.JoinedTask()}}
			if arm.named != 0 {
				body["passes_over_version"] = arm.named
			}
			written := apitest.DecodeBody[planFields](t, apitest.WantStatus(t, "write the default steps of the group "+arm.group,
				f.Call(t, http.MethodPut, defaultPath, f.Daemon, body), http.StatusOK))
			read := apitest.DecodeBody[struct {
				Plan *planFields `json:"plan"`
			}](t, apitest.WantStatus(t, "read the selected plan as a person",
				f.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
			wantGroup, wantVersion := arm.group, 0
			if arm.source == "owner" {
				wantGroup, wantVersion = "owner", 1
			}
			for _, plan := range []*planFields{&written, read.Plan} {
				if plan == nil || plan.Source != arm.source || plan.Group != wantGroup || (plan.Version == nil) != (wantVersion == 0) ||
					plan.Version != nil && *plan.Version != wantVersion {
					t.Fatalf("after the default steps of the group %s, the plan is %+v; want the source %s, the group %s and the version %d",
						arm.group, plan, arm.source, wantGroup, wantVersion)
				}
			}
		})
	}
}

func TestAnOwnerAloneIssueOpenedFromAPullRequestRecordsItsOwnersAcceptanceOfIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	const repo, number = "acme/widgets", 73
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, project, repo)
	rig.Github.Answer(http.MethodGet, "/repos/acme/widgets/issues/73", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"number":73,"repository_url":"https://api.github.com/repos/acme/widgets","pull_request":{"url":"https://api.github.com/repos/acme/widgets/pulls/73"}}`))
	})
	testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
	ownerAlone := func(task map[string]any) map[string]any {
		return map[string]any{"source": "default", "generation": 1, "plan_group": "owner-alone", "tasks": []map[string]any{task}}
	}
	acceptance := func() map[string]any {
		return map[string]any{"id": "acceptance", "role": "acceptance", "agent": "owner", "repository": repo, "pull_request": number, "merges": true}
	}
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, ownerAlone(acceptance())), http.StatusBadRequest, "PLAN_INPUT")
	imported := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "external": "acme/widgets#73"}, "alice")
	rig.Issue.Key = apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "import the issue opened from the pull request", imported, http.StatusCreated)).Key
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, ownerAlone(map[string]any{
		"id": "acceptance", "role": "acceptance", "agent": "owner",
	})), http.StatusBadRequest, "PLAN_INPUT")
	apitest.WantStatus(t, "record the owner's acceptance that merges the opening pull request", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon,
		ownerAlone(acceptance())), http.StatusOK)
	read := apitest.DecodeBody[struct {
		Plan *struct {
			Group string `json:"plan_group"`
			Tasks []struct {
				ID          string `json:"id"`
				Agent       string `json:"agent"`
				PullRequest int    `json:"pull_request"`
				Merges      *bool  `json:"merges"`
			} `json:"tasks"`
		} `json:"plan"`
	}](t, apitest.WantStatus(t, "read the selected plan as a person", rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
	if read.Plan == nil || read.Plan.Group != "owner-alone" || len(read.Plan.Tasks) != 1 || read.Plan.Tasks[0].ID != "acceptance" ||
		read.Plan.Tasks[0].Agent != "owner" || read.Plan.Tasks[0].PullRequest != number || read.Plan.Tasks[0].Merges == nil || !*read.Plan.Tasks[0].Merges {
		t.Fatalf("the selected plan is %+v; want the owner-alone group with the owner's acceptance alone, which merges #%d", read.Plan, number)
	}
}

func TestFixedTaskPlanAcceptsEmptyAttestsLikeOmittedAttests(t *testing.T) {
	f := testserver.NewTaskWorkflowRig(t)
	task := apitest.JoinedTask()
	// The fixed default group keeps the plan's generation, so every write names one plan at generation 1.
	path := "/plans/" + uuid.NewString()
	for write := 1; write <= 3; write++ {
		if write == 2 {
			task["attests"] = []string{}
		}
		if write == 3 {
			task["agent"] = "different-agent"
		}
		response := f.Call(t, http.MethodPut, path, f.Daemon, map[string]any{
			"source": "default", "generation": 1, "plan_group": "default", "tasks": []map[string]any{task},
		})
		if write == 3 {
			apitest.RequireRefused(t, response, http.StatusBadRequest, "PLAN_INPUT")
		} else {
			apitest.WantStatus(t, "select the unchanged fixed task definitions", response, http.StatusOK)
		}
	}
}

func TestReaddedDefaultTaskNeedsOldLaunchEndAndFreshCustody(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"running", "closed"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			owed := map[string]any{"id": "owed", "role": "reviewer"}
			f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), owed)
			revision := f.Revision(t, "owed")
			takePath := "/tasks/owed/take"
			originalTake := apitest.TakeTaskBody(f.Team, uuid.NewString(), revision)
			old := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take owed",
				f.Call(t, http.MethodPost, takePath, f.Daemon, originalTake), http.StatusOK)).Attempt
			worker := f.Worker(t, "session-reviewer")
			binding := f.ConfirmAt(t, old, worker, apitest.TaskWorkflowHead)
			facts := report.Facts{Summary: "Reviewed", Verdict: "pass", Commit: apitest.TaskWorkflowHead, Body: "{}"}
			var accepted report.Receipt
			if state == "closed" {
				accepted = f.ReportFor(t, old, binding, worker, facts)
				apitest.WantStatus(t, "close the old task's custody", f.Call(t, http.MethodPost, "/tasks/owed/release/close", f.Daemon,
					map[string]string{"team_run": f.Team, "attempt": old}), http.StatusOK)
			}
			removed := apitest.WantStatus(t, "remove the owed task", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon,
				map[string]any{"source": "default", "generation": 2, "tasks": []map[string]any{apitest.JoinedTask()}}), http.StatusOK)
			removedID := apitest.DecodeBody[model.PlanRecord](t, removed).ID
			cancelled := apitest.TaskSlotIn(t, f.Workflow(t), "owed")
			if !cancelled.Cancelled || cancelled.Key != "default/owed" {
				t.Fatalf("the removed task did not retain its cancelled slot: %+v", cancelled)
			}

			path := "/plans/" + uuid.NewString()
			body := map[string]any{"source": "default", "generation": 3, "tasks": []map[string]any{apitest.JoinedTask(), owed}}
			apitest.RequireRefused(t, f.Call(t, http.MethodPut, path, f.Daemon, body), http.StatusBadRequest, "PLAN_INPUT")
			if after, afterPlan := f.WorkflowWithPlan(t); afterPlan != removedID || !apitest.TaskSlotIn(t, after, "owed").Cancelled {
				t.Fatalf("refusing re-add before launch end changed the selected workflow: %+v", after)
			}
			apitest.WantStatus(t, "record the exact old launch's end", f.Call(t, http.MethodPut, "/runs/"+old+"/launches/1/execution", f.Daemon,
				report.LaunchExecution{BindingID: binding, TeamRun: f.Team, EndedAt: new(time.Now().UTC())}), http.StatusOK)
			apitest.WantStatus(t, "re-add the same task after the old launch ended", f.Call(t, http.MethodPut, path, f.Daemon, body), http.StatusOK)
			after := f.Workflow(t)
			open := apitest.TaskSlotIn(t, after, "owed")
			if open.Key != cancelled.Key || open.Cancelled || !open.Ready || open.Attempt != "" || open.TeamRun != "" ||
				open.ClosedAt != nil || open.ReleaseID != "" || open.ReadinessRevision <= cancelled.ReadinessRevision {
				t.Fatalf("re-add did not reopen the same task as unheld work with a fresh revision: %+v", open)
			}
			if kept := apitest.TaskAttemptIn(t, after, old); kept.Current || kept.PassStands || len(kept.Launches) != 1 || !kept.Launches[0].Retired {
				t.Fatalf("the cancelled attempt was not retained with a retired launch: %+v", kept)
			}
			apitest.RequireRefused(t, f.Call(t, http.MethodPost, takePath, f.Daemon, originalTake), http.StatusConflict, "RUN_REPORT_CONFLICT")
			team := uuid.NewString()
			apitest.RequireRefused(t, f.Call(t, http.MethodPost, takePath, f.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), revision)), http.StatusConflict, "RUN_REPORT_CONFLICT")
			fresh := f.Take(t, "owed", team)
			if attempt := apitest.TaskAttemptIn(t, f.Workflow(t), fresh); fresh == old || !attempt.Current || attempt.Previous != old || attempt.TaskKey != cancelled.Key {
				t.Fatalf("new take did not get fresh custody of the same task: %+v", attempt)
			}
			receipt, state := accepted.ID, "accepted"
			if receipt == "" {
				late := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the bound old worker's late report still records as history",
					f.Submit(t, old, binding, worker, facts), http.StatusOK))
				if late.ID == "" || late.Run != old || late.Status != report.Historical {
					t.Fatalf("old launch's late report = %+v, want a historical receipt for %s", late, old)
				}
				receipt, state = late.ID, "historical"
			}
			var stored string
			if err := f.Database.Pool.QueryRow(t.Context(), `select state from workflow_run_reports where issue_key = $1 and id = $2`, f.Issue.Key, receipt).Scan(&stored); err != nil || stored != state {
				t.Fatalf("receipt %s was stored as %q, want %q: %v", receipt, stored, state, err)
			}
			final := f.Workflow(t)
			if apitest.TaskSlotIn(t, final, "owed").Attempt != fresh || apitest.TaskAttemptIn(t, final, old).PassStands {
				t.Fatalf("the old receipt changed current custody or became a standing pass: %+v", final)
			}
		})
	}
}

func TestReaddedTaskWaitsForRoundThatStillOwesItsCancelledAttempt(t *testing.T) {
	t.Parallel()
	f := testserver.NewTaskSettlementFixture(t, apitest.JoinedTask(), apitest.ReviewOfJoin("fail"), apitest.ReviewOfJoin("owed"), apitest.ReviewOfJoin("last"))
	join := f.Take(t, "join", f.Team)
	joiner := f.ReportJoin(t, join, apitest.TaskWorkflowHead, apitest.TaskWorkflowHead)
	produced := *apitest.TaskAttemptIn(t, f.Workflow(t), join).Report
	fail, owed, last := f.Take(t, "fail", f.Team), f.Take(t, "owed", f.Team), f.Take(t, "last", f.Team)
	reviewer := f.Worker(t, "session-reviewer")
	owedBinding := f.ConfirmAt(t, owed, reviewer, apitest.TaskWorkflowHead)
	lastBinding := f.ConfirmAt(t, last, reviewer, apitest.TaskWorkflowHead)
	failure := f.ReportReview(t, fail, f.ConfirmAt(t, fail, reviewer, apitest.TaskWorkflowHead), reviewer, "fail")
	apitest.WantStatus(t, "remove one of two outstanding reviews", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
		"source": "default", "generation": 2, "tasks": []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("fail"), apitest.ReviewOfJoin("last")},
	}), http.StatusOK)
	apitest.WantStatus(t, "record the cancelled review's exact end", f.Call(t, http.MethodPut, "/runs/"+owed+"/launches/1/execution", f.Daemon,
		report.LaunchExecution{BindingID: owedBinding, TeamRun: f.Team, EndedAt: new(time.Now().UTC())}), http.StatusOK)
	before, beforePlan := f.WorkflowWithPlan(t)
	if len(before.FailureRounds) != 1 || !slices.Contains(before.FailureRounds[0].Members, owed) || !slices.Contains(before.FailureRounds[0].Members, last) {
		t.Fatalf("the fixture did not leave one round with the cancelled reviewer and the live reviewer: %+v", before.FailureRounds)
	}
	path := "/plans/" + uuid.NewString()
	body := map[string]any{"source": "default", "generation": 3, "tasks": []map[string]any{apitest.JoinedTask(), apitest.ReviewOfJoin("fail"), apitest.ReviewOfJoin("owed"), apitest.ReviewOfJoin("last")}}
	apitest.RequireRefused(t, f.Call(t, http.MethodPut, path, f.Daemon, body), http.StatusBadRequest, "PLAN_INPUT")
	if after, afterPlan := f.WorkflowWithPlan(t); afterPlan != beforePlan || !apitest.TaskSlotIn(t, after, "owed").Cancelled {
		t.Fatalf("the refused re-add changed the selected workflow: %+v", after)
	}
	f.ReportReview(t, last, lastBinding, reviewer, "pass")
	nextJoin := f.TaskWorkflowRig.TakeReturned(t, "join", "", produced, []string{failure.ID})
	settled := f.Workflow(t)
	if len(settled.FailureRounds) != 0 || apitest.TaskSlotIn(t, settled, "join").Attempt != nextJoin {
		t.Fatalf("the holder's return did not settle the round without the cancelled task: %+v", settled)
	}
	f.ReportFor(t, nextJoin, f.ConfirmAt(t, nextJoin, joiner, apitest.TaskWorkflowHead), joiner,
		report.Facts{Summary: "Joined the corrected work", Verdict: "pass", Commit: apitest.TaskWorkflowHead})
	apitest.WantStatus(t, "re-add after the round settled", f.Call(t, http.MethodPut, path, f.Daemon, body), http.StatusOK)
	if fresh := f.Take(t, "owed", uuid.NewString()); fresh == owed {
		t.Fatalf("the newly taken task reused cancelled attempt %s", owed)
	}
}
