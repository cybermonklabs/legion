//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestFoldingSourceRevokesLocalWorkAndKeepsConfirmedOutsideWork(t *testing.T) {
	t.Parallel()
	source := testserver.NewTaskWorkflowRig(t)
	person := testserver.TourPerson("alice")
	project := core.LegionProjectOfForTest(source.Issue.Key)
	const repository = "acme/source"
	testserver.SetDefaultRepository(t, source.Handler, project, repository)
	parent := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create the source's Legion parent",
		apitest.DispatchRequest(t, source.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "Parent receiving the local work", "labels": []string{"legion"}, "force": true,
		}, "alice"), http.StatusCreated))
	apitest.WantStatus(t, "attach the source child to its parent", source.Call(t, http.MethodPatch, "", person,
		map[string]any{"parent": parent.Key}), http.StatusOK)
	architect := source.Worker(t, "session-fold-outside-parent")
	parentRig := source
	parentRig.Issue = parent
	apitest.WantStatus(t, "publish the proven parent architect", parentRig.Call(t, http.MethodPut, "/role-holder-session-set", source.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}}}), http.StatusOK)

	read := func() legionkit.IssueWorkflowSnapshotForTest {
		t.Helper()
		return apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the source task custody",
			source.Call(t, http.MethodGet, "/workflow", person, nil), http.StatusOK))
	}
	localTeam := testserver.ActivateTaskTeam(t, source)
	localPlan := read().PlanCustody
	if localPlan == nil || localPlan.Attempt == "" || localPlan.TeamRun != localTeam {
		t.Fatalf("the source has no grant for its local planning team: %+v", localPlan)
	}
	const localTask, outsideTask, stopTask, endedTask, reservedTask, newTask = "local", "outside", "outside-stop", "outside-ended", "reserved", "unclaimed"
	work := []string{localTask, outsideTask, stopTask, endedTask, reservedTask, newTask}
	tasks := make([]map[string]any, 0, len(work)+1)
	for _, task := range work {
		tasks = append(tasks, map[string]any{"id": task, "role": "implementer"})
	}
	tasks = append(tasks, apitest.GraphTester("check", work...))
	apitest.WantStatus(t, "select one source plan for distinct local and outside work", source.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), source.Daemon,
		map[string]any{"source": "default", "generation": 1, "plan_attempt": localPlan.Attempt, "architect_session": "session-architect", "tasks": tasks}), http.StatusOK)
	apitest.WantStatus(t, "move the source child to verification", source.Call(t, http.MethodPatch, "", person, map[string]any{"status": "testing"}), http.StatusOK)

	executing, outsideTeam := testserver.ActiveTaskTeam(t, source.RouteTour)
	takeOutside := func(task string) workflowstore.TaskGrant {
		t.Helper()
		return apitest.DecodeBody[workflowstore.TaskGrant](t, apitest.WantStatus(t, "take "+task+" through the outside team's active plan grant",
			source.Call(t, http.MethodPost, "/tasks/"+task+"/take", executing.Daemon, apitest.OutsideTaskTakeBody(executing.Issue.Key,
				outsideTeam, source.Revision(t, task), repository, "implementer")), http.StatusOK))
	}
	local := source.Take(t, localTask, localTeam)
	localWorker := source.Worker(t, "session-fold-local-worker")
	localBinding := source.Confirm(t, local, localTeam, localWorker)
	outside, stopped, reserved := takeOutside(outsideTask), takeOutside(stopTask), takeOutside(reservedTask)
	ended := takeOutside(endedTask)
	outsideWorker := executing.Worker(t, "session-fold-outside-worker")
	stopWorker := executing.Worker(t, "session-fold-outside-stopped-worker")
	endedWorker := executing.Worker(t, "session-fold-outside-ended-worker")
	launchPath := func(attempt string) string { return "/runs/" + attempt + "/launches/1" }
	confirmOutside := func(grant workflowstore.TaskGrant, worker testserver.TourCaller, binding string) *httptest.ResponseRecorder {
		t.Helper()
		return source.Call(t, http.MethodPut, launchPath(grant.Attempt)+apitest.DurableReportBind, executing.Daemon, report.Binding{
			TeamRun: outsideTeam, Session: worker.Token, BindingID: binding, ReadinessRevision: source.LaunchRevision(t, grant.Attempt),
		})
	}
	outsideBinding, stopBinding := uuid.NewString(), uuid.NewString()
	apitest.WantStatus(t, "confirm the outside task with its own daemon", confirmOutside(outside, outsideWorker, outsideBinding), http.StatusOK)
	apitest.WantStatus(t, "confirm the task whose outside team will stop", confirmOutside(stopped, stopWorker, stopBinding), http.StatusOK)
	endedBinding := uuid.NewString()
	apitest.WantStatus(t, "confirm the outside launch whose end will be recorded", confirmOutside(ended, endedWorker, endedBinding), http.StatusOK)
	eligible := func(grant workflowstore.TaskGrant, worker testserver.TourCaller, binding string) *httptest.ResponseRecorder {
		t.Helper()
		request := source.RequestFor(t, http.MethodGet, launchPath(grant.Attempt)+"?task="+url.QueryEscape(grant.Task), executing.Daemon, nil)
		request.Header.Set("X-Dispatch-Task-Session", worker.Token)
		request.Header.Set("X-Dispatch-Task-Team", outsideTeam)
		request.Header.Set("X-Dispatch-Task-Binding", binding)
		return source.Serve(request)
	}
	outsideDirect := func() *httptest.ResponseRecorder {
		t.Helper()
		return source.Call(t, http.MethodGet, launchPath(outside.Attempt)+"?task="+url.QueryEscape(outside.Task), outsideWorker, nil)
	}
	localEligibility := func() *httptest.ResponseRecorder {
		t.Helper()
		return source.Call(t, http.MethodGet, launchPath(local)+"?task="+localTask, localWorker, nil)
	}
	apitest.WantStatus(t, "the local launch is eligible before the fold", localEligibility(), http.StatusOK)
	apitest.WantStatus(t, "the outside daemon proves the exact binding before the fold", eligible(outside, outsideWorker, outsideBinding), http.StatusOK)
	apitest.WantStatus(t, "the outside worker proves the same launch directly", outsideDirect(), http.StatusOK)
	apitest.WantStatus(t, "the second outside launch is eligible before the fold", eligible(stopped, stopWorker, stopBinding), http.StatusOK)
	before := read()
	oldLocal := apitest.TaskAttemptIn(t, *before.TaskWorkflow, local)
	oldOutside := apitest.TaskAttemptIn(t, *before.TaskWorkflow, outside.Attempt)
	if !before.Open || !oldLocal.Current || oldLocal.TeamIssue != source.Issue.Key || oldLocal.TeamRun != localTeam ||
		!oldOutside.Current || oldOutside.TeamIssue != executing.Issue.Key || oldOutside.TeamRun != outsideTeam ||
		oldOutside.LatestLaunch() == nil || oldOutside.LatestLaunch().Session != outsideWorker.Token {
		t.Fatalf("the open source must hold distinct local and outside launches: local=%+v outside=%+v", oldLocal, oldOutside)
	}

	apitest.WantStatus(t, "the proven parent architect folds the verifying source", source.Call(t, http.MethodPatch, "", architect, map[string]any{
		"status": "done", "folded_into": parent.Key, "fold_reason": "The parent will finish the local work.", "expected_sequence": before.Revision,
	}), http.StatusOK)
	closed := apitest.DecodeBody[issues.IssueCloseStateForTest](t, apitest.WantStatus(t, "read the actual folded close", source.Call(t, http.MethodGet, "/close", person, nil), http.StatusOK))
	if closed.State != "closed" || closed.Disposition == nil || *closed.Disposition != model.IssueCloseCancelled || closed.FoldedInto != parent.Key {
		t.Fatalf("close receipt = %+v, want a cancellation into %s", closed, parent.Key)
	}
	after := read()
	localSlot := apitest.TaskSlotIn(t, *after.TaskWorkflow, localTask)
	outsideSlot := apitest.TaskSlotIn(t, *after.TaskWorkflow, outsideTask)
	heldOutside := apitest.TaskAttemptIn(t, *after.TaskWorkflow, outside.Attempt)
	if localSlot.Attempt != local || !localSlot.ReleaseRequired || localSlot.LaunchReady {
		t.Errorf("the folded child's local attempt needs release and cannot launch: %+v", localSlot)
	}
	if outsideSlot.Attempt != outside.Attempt || outsideSlot.TeamRun != outsideTeam || outsideSlot.ClosedAt != nil || outsideSlot.ReleaseRequired ||
		!heldOutside.Current || heldOutside.TeamIssue != executing.Issue.Key || !reflect.DeepEqual(oldOutside.LatestLaunch(), heldOutside.LatestLaunch()) {
		t.Errorf("fold changed the held outside attempt or its exact launch: slot=%+v attempt=%+v", outsideSlot, heldOutside)
	}
	apitest.WantStatus(t, "the old local worker cannot receive more work", localEligibility(), http.StatusConflict)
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
	apitest.WantStatus(t, "the outside daemon can recover the original confirmed launch after a restart",
		confirmOutside(outside, outsideWorker, outsideBinding), http.StatusOK)
	apitest.WantStatus(t, "the outside daemon cannot change the recovered launch binding",
		confirmOutside(outside, outsideWorker, uuid.NewString()), http.StatusConflict)
	apitest.WantStatus(t, "a reserved outside attempt cannot start its first launch on the folded source",
		confirmOutside(reserved, outsideWorker, uuid.NewString()), http.StatusConflict)
	apitest.WantStatus(t, "an outside team cannot take new work on the folded source", source.Call(t, http.MethodPost, "/tasks/"+newTask+"/take", executing.Daemon,
		apitest.OutsideTaskTakeBody(executing.Issue.Key, outsideTeam, source.Revision(t, newTask), repository, "implementer")), http.StatusConflict)

	facts := report.Facts{Summary: "Finished the exact work already started", Commit: apitest.TaskWorkflowHead, Body: "{}"}
	localReceipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "retain the late local report as history",
		source.Submit(t, local, localBinding, localWorker, facts), http.StatusOK))
	if localReceipt.ID == "" || localReceipt.Run != local || localReceipt.Status != report.Historical {
		t.Errorf("folded local report = %+v, want an exact historical receipt", localReceipt)
	}
	outsideReceipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "report for the original outside attempt without retaking it",
		source.Submit(t, outside.Attempt, outsideBinding, outsideWorker, facts), http.StatusOK))
	reported := read()
	result := apitest.TaskAttemptIn(t, *reported.TaskWorkflow, outside.Attempt)
	if outsideReceipt.ID == "" || outsideReceipt.Issue != source.Issue.Key || outsideReceipt.Run != outside.Attempt ||
		outsideReceipt.Launch != 1 || outsideReceipt.Session != outsideWorker.Token || outsideReceipt.Status != report.Accepted ||
		!outsideReceipt.Facts.SameAs(facts) || result.Report == nil || result.Report.ID != outsideReceipt.ID || !result.PassStands || reported.Open {
		t.Errorf("the live outside team's exact report must stand on the closed source: receipt=%+v attempt=%+v", outsideReceipt, result)
	}

	apitest.WantStatus(t, "the retained outside launch is eligible before its end is recorded", eligible(ended, endedWorker, endedBinding), http.StatusOK)
	apitest.WantStatus(t, "the retained outside launch can be reconfirmed before its end is recorded",
		confirmOutside(ended, endedWorker, endedBinding), http.StatusOK)
	endedAt := time.Now().UTC().Truncate(time.Microsecond)
	apitest.WantStatus(t, "the outside daemon records the process exit time", source.Call(t, http.MethodPut,
		launchPath(ended.Attempt)+"/execution", executing.Daemon, report.LaunchExecution{
			TeamRun: outsideTeam, BindingID: endedBinding, EndedAt: &endedAt,
		}), http.StatusOK)
	apitest.WantStatus(t, "a process exit time alone does not fence the retained scope", eligible(ended, endedWorker, endedBinding), http.StatusOK)
	apitest.WantStatus(t, "the outside daemon records the exact stopped scope", source.Call(t, http.MethodPut,
		launchPath(ended.Attempt)+"/execution", executing.Daemon,
		stoppedOutsideExecution(outsideTeam, endedBinding, endedWorker.Token, endedAt)), http.StatusOK)
	endedAttempt := apitest.TaskAttemptIn(t, *read().TaskWorkflow, ended.Attempt)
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
		if check.response.Code != http.StatusConflict || apitest.ResponseCode(t, check.response) != "RUN_REPORT_CONFLICT" {
			t.Errorf("ended outside launch %s returned %d %s, want 409 RUN_REPORT_CONFLICT", check.name, check.response.Code, check.response.Body)
		}
	}
	endedReceipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "the ended worker can submit its original report",
		source.Submit(t, ended.Attempt, endedBinding, endedWorker, facts), http.StatusOK))
	if endedReceipt.ID == "" || endedReceipt.Issue != source.Issue.Key || endedReceipt.Run != ended.Attempt ||
		endedReceipt.Launch != 1 || endedReceipt.Session != endedWorker.Token || endedReceipt.Status != report.Accepted ||
		!endedReceipt.Facts.SameAs(facts) {
		t.Errorf("ended outside launch report lost its accepted identity: %+v", endedReceipt)
	}

	releasePath := "/tasks/" + stopTask + "/release"
	releaseBody := map[string]string{"team_run": outsideTeam, "attempt": stopped.Attempt}
	apitest.WantStatus(t, "the source daemon cannot close another team's grant", source.Call(t, http.MethodPost, releasePath+"/close", source.Daemon, releaseBody), http.StatusConflict)
	apitest.WantStatus(t, "stop the outside team's own issue", executing.Call(t, http.MethodPatch, "", person, map[string]any{"status": "backlog"}), http.StatusOK)
	apitest.WantStatus(t, "the executing team's own stop fences its launch", eligible(stopped, stopWorker, stopBinding), http.StatusConflict)
	release := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "the executing daemon closes its own stopped grant",
		source.Call(t, http.MethodPost, releasePath+"/close", executing.Daemon, releaseBody), http.StatusOK))
	if release.ReleaseID == "" || release.ClosedAt == nil || !slices.Equal(release.Launches, []workflowstore.LaunchEnd{{Attempt: stopped.Attempt, Number: 1}}) {
		t.Fatalf("outside close must identify that exact launch: %+v", release)
	}
	open := report.TaskOpenInput{TeamRun: outsideTeam, ReleaseID: release.ReleaseID,
		Ended: []report.LaunchEnd{{Attempt: stopped.Attempt, Number: 1, BindingID: stopBinding}}}
	apitest.RequireRefused(t, source.Call(t, http.MethodPost, releasePath+"/open", executing.Daemon, open),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	apitest.WantStatus(t, "the outside daemon records the stopped grant's exact scope end", source.Call(t, http.MethodPut,
		launchPath(stopped.Attempt)+"/execution", executing.Daemon,
		stoppedOutsideExecution(outsideTeam, stopBinding, stopWorker.Token, time.Now())), http.StatusOK)
	apitest.WantStatus(t, "the executing daemon releases only its ended attempt",
		source.Call(t, http.MethodPost, releasePath+"/open", executing.Daemon, open), http.StatusOK)
	released := read()
	if stop := apitest.TaskSlotIn(t, *released.TaskWorkflow, stopTask); stop.Attempt != "" || stop.ClosedAt != nil {
		t.Errorf("the stopped attempt still holds its released slot: %+v", stop)
	}
	if other := apitest.TaskSlotIn(t, *released.TaskWorkflow, outsideTask); other.Attempt != outside.Attempt || other.ClosedAt != nil {
		t.Errorf("releasing the stopped attempt changed the other outside slot: %+v", other)
	}

	localRelease := "/tasks/" + localTask + "/release"
	localClosed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "the source daemon closes its own revoked grant",
		source.Call(t, http.MethodPost, localRelease+"/close", source.Daemon, map[string]string{"team_run": localTeam, "attempt": local}), http.StatusOK))
	apitest.AssertRefusedOnClosedIssue(t, "open the folded source's own task", source.Call(t, http.MethodPost, localRelease+"/open", source.Daemon,
		report.TaskOpenInput{TeamRun: localTeam, ReleaseID: localClosed.ReleaseID,
			Ended: []report.LaunchEnd{{Attempt: local, Number: 1, BindingID: localBinding}}}))
	if slot := apitest.TaskSlotIn(t, *read().TaskWorkflow, localTask); slot.ClosedAt == nil || slot.Attempt != local {
		t.Errorf("the refused open changed the folded source's own task: %+v", slot)
	}
}
