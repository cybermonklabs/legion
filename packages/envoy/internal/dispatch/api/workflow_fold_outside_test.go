package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestFoldingSourceRevokesLocalWorkAndKeepsConfirmedOutsideWork(t *testing.T) {
	t.Parallel()
	source := newTaskWorkflowRig(t)
	person := tourPerson("alice")
	project := legionProjectOf(source.issue.Key)
	const repository = "acme/source"
	setDefaultRepository(t, source.handler, project, repository)
	parent := decodeBody[tourIssue](t, wantStatus(t, "create the source's Legion parent",
		dispatchRequest(t, source.handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "Parent receiving the local work", "labels": []string{"legion"}, "force": true,
		}, "alice"), http.StatusCreated))
	wantStatus(t, "attach the source child to its parent", source.call(t, http.MethodPatch, "", person,
		map[string]any{"parent": parent.Key}), http.StatusOK)
	architect := source.worker(t, "session-fold-outside-parent")
	parentRig := source
	parentRig.issue = parent
	wantStatus(t, "publish the proven parent architect", parentRig.call(t, http.MethodPut, "/role-holder-session-set", source.daemon,
		map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: architect.Token}}}), http.StatusOK)

	read := func() issueWorkflowSnapshot {
		t.Helper()
		return decodeBody[issueWorkflowSnapshot](t, wantStatus(t, "read the source task custody",
			source.call(t, http.MethodGet, "/workflow", person, nil), http.StatusOK))
	}
	localTeam := activateTaskTeam(t, source)
	localPlan := read().PlanCustody
	if localPlan == nil || localPlan.Attempt == "" || localPlan.TeamRun != localTeam {
		t.Fatalf("the source has no grant for its local planning team: %+v", localPlan)
	}
	const localTask, outsideTask, stopTask, endedTask, reservedTask, newTask = "local", "outside", "outside-stop", "outside-ended", "reserved", "unclaimed"
	tasks := make([]map[string]any, 0, 6)
	for _, task := range []string{localTask, outsideTask, stopTask, endedTask, reservedTask, newTask} {
		tasks = append(tasks, map[string]any{"id": task, "role": "implementer"})
	}
	wantStatus(t, "select one source plan for distinct local and outside work", source.call(t, http.MethodPut, "/plans/"+uuid.NewString(), source.daemon,
		map[string]any{"source": "default", "generation": 1, "plan_attempt": localPlan.Attempt, "architect_session": "session-architect", "tasks": tasks}), http.StatusOK)
	wantStatus(t, "move the source child to verification", source.call(t, http.MethodPatch, "", person, map[string]any{"status": "testing"}), http.StatusOK)

	executing, outsideTeam := activeTaskTeam(t, source.routeTour)
	takeOutside := func(task string) workflowstore.TaskGrant {
		t.Helper()
		return decodeBody[workflowstore.TaskGrant](t, wantStatus(t, "take "+task+" through the outside team's active plan grant",
			source.call(t, http.MethodPost, "/tasks/"+task+"/take", executing.daemon, outsideTaskTakeBody(executing.issue.Key,
				outsideTeam, source.revision(t, task), repository, "implementer")), http.StatusOK))
	}
	local := source.take(t, localTask, localTeam)
	localWorker := source.worker(t, "session-fold-local-worker")
	localBinding := source.confirm(t, local, localTeam, localWorker)
	outside, stopped, reserved := takeOutside(outsideTask), takeOutside(stopTask), takeOutside(reservedTask)
	ended := takeOutside(endedTask)
	outsideWorker := executing.worker(t, "session-fold-outside-worker")
	stopWorker := executing.worker(t, "session-fold-outside-stopped-worker")
	endedWorker := executing.worker(t, "session-fold-outside-ended-worker")
	launchPath := func(attempt string) string { return "/runs/" + attempt + "/launches/1" }
	confirmOutside := func(grant workflowstore.TaskGrant, worker tourCaller, binding string) *httptest.ResponseRecorder {
		t.Helper()
		return source.call(t, http.MethodPut, launchPath(grant.Attempt)+durableReportBind, executing.daemon, report.Binding{
			TeamRun: outsideTeam, Session: worker.Token, BindingID: binding, ReadinessRevision: source.launchRevision(t, grant.Attempt),
		})
	}
	outsideBinding, stopBinding := uuid.NewString(), uuid.NewString()
	wantStatus(t, "confirm the outside task with its own daemon", confirmOutside(outside, outsideWorker, outsideBinding), http.StatusOK)
	wantStatus(t, "confirm the task whose outside team will stop", confirmOutside(stopped, stopWorker, stopBinding), http.StatusOK)
	endedBinding := uuid.NewString()
	wantStatus(t, "confirm the outside launch whose end will be recorded", confirmOutside(ended, endedWorker, endedBinding), http.StatusOK)
	eligible := func(grant workflowstore.TaskGrant, worker tourCaller, binding string) *httptest.ResponseRecorder {
		t.Helper()
		request := source.requestFor(t, http.MethodGet, launchPath(grant.Attempt)+"?task="+url.QueryEscape(grant.Task), executing.daemon, nil)
		request.Header.Set("X-Dispatch-Task-Session", worker.Token)
		request.Header.Set("X-Dispatch-Task-Team", outsideTeam)
		request.Header.Set("X-Dispatch-Task-Binding", binding)
		return source.serve(request)
	}
	outsideDirect := func() *httptest.ResponseRecorder {
		t.Helper()
		return source.call(t, http.MethodGet, launchPath(outside.Attempt)+"?task="+url.QueryEscape(outside.Task), outsideWorker, nil)
	}
	localEligibility := func() *httptest.ResponseRecorder {
		t.Helper()
		return source.call(t, http.MethodGet, launchPath(local)+"?task="+localTask, localWorker, nil)
	}
	wantStatus(t, "the local launch is eligible before the fold", localEligibility(), http.StatusOK)
	wantStatus(t, "the outside daemon proves the exact binding before the fold", eligible(outside, outsideWorker, outsideBinding), http.StatusOK)
	wantStatus(t, "the outside worker proves the same launch directly", outsideDirect(), http.StatusOK)
	wantStatus(t, "the second outside launch is eligible before the fold", eligible(stopped, stopWorker, stopBinding), http.StatusOK)
	before := read()
	oldLocal := taskAttemptIn(t, *before.TaskWorkflow, local)
	oldOutside := taskAttemptIn(t, *before.TaskWorkflow, outside.Attempt)
	if !before.Open || !oldLocal.Current || oldLocal.TeamIssue != source.issue.Key || oldLocal.TeamRun != localTeam ||
		!oldOutside.Current || oldOutside.TeamIssue != executing.issue.Key || oldOutside.TeamRun != outsideTeam ||
		oldOutside.LatestLaunch() == nil || oldOutside.LatestLaunch().Session != outsideWorker.Token {
		t.Fatalf("the open source must hold distinct local and outside launches: local=%+v outside=%+v", oldLocal, oldOutside)
	}

	wantStatus(t, "the proven parent architect folds the verifying source", source.call(t, http.MethodPatch, "", architect, map[string]any{
		"status": "done", "folded_into": parent.Key, "fold_reason": "The parent will finish the local work.", "expected_sequence": before.Revision,
	}), http.StatusOK)
	closed := decodeBody[issueCloseState](t, wantStatus(t, "read the actual folded close", source.call(t, http.MethodGet, "/close", person, nil), http.StatusOK))
	if closed.State != "closed" || closed.Disposition == nil || *closed.Disposition != model.IssueCloseCancelled || closed.FoldedInto != parent.Key {
		t.Fatalf("close receipt = %+v, want a cancellation into %s", closed, parent.Key)
	}
	after := read()
	localSlot := taskSlotIn(t, *after.TaskWorkflow, localTask)
	outsideSlot := taskSlotIn(t, *after.TaskWorkflow, outsideTask)
	heldOutside := taskAttemptIn(t, *after.TaskWorkflow, outside.Attempt)
	if localSlot.Attempt != local || !localSlot.ReleaseRequired || localSlot.LaunchReady {
		t.Errorf("the folded child's local attempt needs release and cannot launch: %+v", localSlot)
	}
	if outsideSlot.Attempt != outside.Attempt || outsideSlot.TeamRun != outsideTeam || outsideSlot.ClosedAt != nil || outsideSlot.ReleaseRequired ||
		!heldOutside.Current || heldOutside.TeamIssue != executing.issue.Key || !reflect.DeepEqual(oldOutside.LatestLaunch(), heldOutside.LatestLaunch()) {
		t.Errorf("fold changed the held outside attempt or its exact launch: slot=%+v attempt=%+v", outsideSlot, heldOutside)
	}
	wantStatus(t, "the old local worker cannot receive more work", localEligibility(), http.StatusConflict)
	for _, probe := range []struct {
		name     string
		response *httptest.ResponseRecorder
	}{
		{"the outside daemon's established binding", eligible(outside, outsideWorker, outsideBinding)},
		{"the bound outside worker directly", outsideDirect()},
		{"the outside launch whose team has yet to stop", eligible(stopped, stopWorker, stopBinding)},
	} {
		if probe.response.Code != http.StatusOK {
			t.Errorf("source fold revoked %s: %d %s", probe.name, probe.response.Code, probe.response.Body)
		}
	}
	wantStatus(t, "the outside daemon can recover the original confirmed launch after a restart",
		confirmOutside(outside, outsideWorker, outsideBinding), http.StatusOK)
	wantStatus(t, "the outside daemon cannot change the recovered launch binding",
		confirmOutside(outside, outsideWorker, uuid.NewString()), http.StatusConflict)
	wantStatus(t, "a reserved outside attempt cannot start its first launch on the folded source",
		confirmOutside(reserved, outsideWorker, uuid.NewString()), http.StatusConflict)
	wantStatus(t, "an outside team cannot take new work on the folded source", source.call(t, http.MethodPost, "/tasks/"+newTask+"/take", executing.daemon,
		outsideTaskTakeBody(executing.issue.Key, outsideTeam, source.revision(t, newTask), repository, "implementer")), http.StatusConflict)

	facts := report.Facts{Summary: "Finished the exact work already started", Commit: taskWorkflowHead, Body: "{}"}
	localReceipt := decodeBody[report.Receipt](t, wantStatus(t, "retain the late local report as history",
		source.submit(t, local, localBinding, localWorker, facts), http.StatusOK))
	if localReceipt.ID == "" || localReceipt.Run != local || localReceipt.Status != report.Historical {
		t.Errorf("folded local report = %+v, want an exact historical receipt", localReceipt)
	}
	outsideReceipt := decodeBody[report.Receipt](t, wantStatus(t, "report for the original outside attempt without retaking it",
		source.submit(t, outside.Attempt, outsideBinding, outsideWorker, facts), http.StatusOK))
	reported := read()
	result := taskAttemptIn(t, *reported.TaskWorkflow, outside.Attempt)
	if outsideReceipt.ID == "" || outsideReceipt.Issue != source.issue.Key || outsideReceipt.Run != outside.Attempt ||
		outsideReceipt.Launch != 1 || outsideReceipt.Session != outsideWorker.Token || outsideReceipt.Status != report.Accepted ||
		!outsideReceipt.Facts.SameAs(facts) || result.Report == nil || result.Report.ID != outsideReceipt.ID || !result.PassStands || reported.Open {
		t.Errorf("the live outside team's exact report must stand on the closed source: receipt=%+v attempt=%+v", outsideReceipt, result)
	}

	wantStatus(t, "the retained outside launch is eligible before its end is recorded", eligible(ended, endedWorker, endedBinding), http.StatusOK)
	wantStatus(t, "the retained outside launch can be reconfirmed before its end is recorded",
		confirmOutside(ended, endedWorker, endedBinding), http.StatusOK)
	endedAt := time.Now().UTC().Truncate(time.Microsecond)
	wantStatus(t, "the outside daemon records the process exit time", source.call(t, http.MethodPut,
		launchPath(ended.Attempt)+"/execution", executing.daemon, report.LaunchExecution{
			TeamRun: outsideTeam, BindingID: endedBinding, EndedAt: &endedAt,
		}), http.StatusOK)
	wantStatus(t, "a process exit time alone does not fence the retained scope", eligible(ended, endedWorker, endedBinding), http.StatusOK)
	wantStatus(t, "the outside daemon records the exact stopped scope", source.call(t, http.MethodPut,
		launchPath(ended.Attempt)+"/execution", executing.daemon,
		stoppedOutsideExecution(outsideTeam, endedBinding, endedWorker.Token, endedAt)), http.StatusOK)
	endedAttempt := taskAttemptIn(t, *read().TaskWorkflow, ended.Attempt)
	recorded := endedAttempt.LatestLaunch()
	if recorded == nil || recorded.Retired || recorded.EndedAt == nil || !recorded.EndedAt.Equal(endedAt) ||
		recorded.ScopeEndedAt == nil || !recorded.ScopeEndedAt.Equal(endedAt) {
		t.Fatalf("the retained launch must hold its end without retirement: %+v", recorded)
	}
	for _, check := range []struct {
		name     string
		response *httptest.ResponseRecorder
	}{
		{"lookup", eligible(ended, endedWorker, endedBinding)},
		{"reconfirmation", confirmOutside(ended, endedWorker, endedBinding)},
	} {
		if check.response.Code != http.StatusConflict || responseCode(t, check.response) != "RUN_REPORT_CONFLICT" {
			t.Errorf("ended outside launch %s returned %d %s, want 409 RUN_REPORT_CONFLICT", check.name, check.response.Code, check.response.Body)
		}
	}
	endedReceipt := decodeBody[report.Receipt](t, wantStatus(t, "the ended worker can submit its original report",
		source.submit(t, ended.Attempt, endedBinding, endedWorker, facts), http.StatusOK))
	if endedReceipt.ID == "" || endedReceipt.Issue != source.issue.Key || endedReceipt.Run != ended.Attempt ||
		endedReceipt.Launch != 1 || endedReceipt.Session != endedWorker.Token || endedReceipt.Status != report.Accepted ||
		!endedReceipt.Facts.SameAs(facts) {
		t.Errorf("ended outside launch report lost its accepted identity: %+v", endedReceipt)
	}

	releasePath := "/tasks/" + stopTask + "/release"
	releaseBody := map[string]string{"team_run": outsideTeam, "attempt": stopped.Attempt}
	wantStatus(t, "the source daemon cannot close another team's grant", source.call(t, http.MethodPost, releasePath+"/close", source.daemon, releaseBody), http.StatusConflict)
	wantStatus(t, "stop the outside team's own issue", executing.call(t, http.MethodPatch, "", person, map[string]any{"status": "backlog"}), http.StatusOK)
	wantStatus(t, "the executing team's own stop fences its launch", eligible(stopped, stopWorker, stopBinding), http.StatusConflict)
	release := decodeBody[workflowstore.TaskRelease](t, wantStatus(t, "the executing daemon closes its own stopped grant",
		source.call(t, http.MethodPost, releasePath+"/close", executing.daemon, releaseBody), http.StatusOK))
	if release.ReleaseID == "" || release.ClosedAt == nil || !slices.Equal(release.Launches, []workflowstore.LaunchEnd{{Attempt: stopped.Attempt, Number: 1}}) {
		t.Fatalf("outside close must identify that exact launch: %+v", release)
	}
	open := report.TaskOpenInput{TeamRun: outsideTeam, ReleaseID: release.ReleaseID,
		Ended: []report.LaunchEnd{{Attempt: stopped.Attempt, Number: 1, BindingID: stopBinding}}}
	requireRefused(t, source.call(t, http.MethodPost, releasePath+"/open", executing.daemon, open),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	wantStatus(t, "the outside daemon records the stopped grant's exact scope end", source.call(t, http.MethodPut,
		launchPath(stopped.Attempt)+"/execution", executing.daemon,
		stoppedOutsideExecution(outsideTeam, stopBinding, stopWorker.Token, time.Now())), http.StatusOK)
	wantStatus(t, "the executing daemon releases only its ended attempt",
		source.call(t, http.MethodPost, releasePath+"/open", executing.daemon, open), http.StatusOK)
	released := read()
	if stop := taskSlotIn(t, *released.TaskWorkflow, stopTask); stop.Attempt != "" || stop.ClosedAt != nil {
		t.Errorf("the stopped attempt still holds its released slot: %+v", stop)
	}
	if other := taskSlotIn(t, *released.TaskWorkflow, outsideTask); other.Attempt != outside.Attempt || other.ClosedAt != nil {
		t.Errorf("releasing the stopped attempt changed the other outside slot: %+v", other)
	}
}
