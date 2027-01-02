//go:build testhooks

package workflow_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestCorrectedTaskLaunchUsesCurrentInheritedRepository(t *testing.T) {
	t.Parallel()
	const explicit, previousDefault, currentDefault = "acme/explicit", "acme/previous", "acme/current"
	const task = "work"
	rig := testserver.NewTaskWorkflowRig(t)
	for _, repository := range []string{explicit, previousDefault, currentDefault} {
		rig.ServeRepositoryRead(repository)
	}
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	testserver.SetDefaultRepository(t, rig.Handler, project, previousDefault)
	person := testserver.TourPerson("alice")
	setIssueRepository := func(repository any) {
		t.Helper()
		apitest.WantStatus(t, "change the issue's repository", rig.Call(t, http.MethodPatch, "", person,
			map[string]any{"repo": repository}), http.StatusOK)
	}
	setIssueRepository(explicit)
	rig.SetPlan(t, map[string]any{"id": task, "role": "implementer"})
	team := uuid.NewString()
	original := rig.Take(t, task, team)
	setIssueRepository(nil)
	replacement := readRepositoryCorrectionWorkflow(t, rig).Tasks[0]
	if replacement.Attempt == "" || replacement.Attempt == original || replacement.TeamRun != team || !replacement.LaunchReady {
		t.Fatalf("clearing the issue repository did not ready a replacement attempt: %+v", replacement)
	}
	testserver.SetDefaultRepository(t, rig.Handler, project, currentDefault)
	issue := apitest.DecodeBody[struct {
		ResolvedRepository string `json:"resolved_repo"`
	}](t, apitest.WantStatus(t, "read the issue's new effective repository", rig.Call(t, http.MethodGet, "", person, nil), http.StatusOK))
	if issue.ResolvedRepository != currentDefault {
		t.Fatalf("effective repository = %q, want %q", issue.ResolvedRepository, currentDefault)
	}
	current := readRepositoryCorrectionWorkflow(t, rig).Tasks[0]
	if current.Attempt != replacement.Attempt || !current.LaunchReady {
		t.Fatalf("changing the inherited repository should leave the unplaced replacement ready: %+v", current)
	}
	answer := rig.Call(t, http.MethodPut, "/runs/"+current.Attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon,
		report.Binding{BindingID: uuid.NewString(), TeamRun: team, ReadinessRevision: current.ReadinessRevision, Repository: currentDefault})
	confirmation := apitest.DecodeBody[report.Confirmation](t,
		apitest.WantStatus(t, "launch at the current inherited repository", answer, http.StatusOK))
	if got := confirmation.Placement; got == nil || got.Repository != currentDefault {
		t.Fatalf("replacement placement is %+v, want %s", got, currentDefault)
	}
}

func TestOutsideUnlaunchedGrantCanRetakeAfterRepositoryCorrection(t *testing.T) {
	t.Parallel()
	const before, after = "acme/source", "acme/corrected"
	const task = "work"
	source := testserver.NewTaskWorkflowRig(t)
	for _, repository := range []string{before, after} {
		source.ServeRepositoryRead(repository)
	}
	person := testserver.TourPerson("alice")
	setIssueRepository := func(repository string) {
		t.Helper()
		apitest.WantStatus(t, "set the source task's issue repository", source.Call(t, http.MethodPatch, "", person,
			map[string]any{"repo": repository}), http.StatusOK)
	}
	setIssueRepository(before)
	source.SetPlan(t, map[string]any{"id": task, "role": "implementer"})
	taker, run := testserver.ActiveTaskTeam(t, source.RouteTour)
	read := func() workflowstore.TaskWorkflow {
		t.Helper()
		return *testserver.ReadDependencyWorkflow(t, source).TaskWorkflow
	}
	initial := apitest.TaskSlotIn(t, read(), task)
	path := "/tasks/" + task + "/take"
	request := apitest.OutsideTaskTakeBody(taker.Issue.Key, run, initial.ReadinessRevision, before, "implementer")
	original := apitest.DecodeBody[workflowstore.TaskGrant](t, apitest.WantStatus(t, "take the original task without confirming a launch",
		source.Call(t, http.MethodPost, path, taker.Daemon, request), http.StatusOK))
	replayed := apitest.DecodeBody[workflowstore.TaskGrant](t, apitest.WantStatus(t, "replay the unlaunched take in the old repository",
		source.Call(t, http.MethodPost, path, taker.Daemon, request), http.StatusOK))
	unlaunched := apitest.TaskAttemptIn(t, read(), original.Attempt)
	if original != replayed || original.TeamRun != run || !unlaunched.Current || unlaunched.LatestLaunch() != nil || unlaunched.Report != nil {
		t.Fatalf("setup did not record one current unlaunched outside grant: original=%+v replay=%+v attempt=%+v", original, replayed, unlaunched)
	}
	setIssueRepository(after)
	current := apitest.TaskSlotIn(t, read(), task)
	old := apitest.OutsideTaskTakeBody(taker.Issue.Key, run, current.ReadinessRevision, before, "implementer")
	apitest.RequireRefused(t, source.Call(t, http.MethodPost, path, taker.Daemon, old), http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	corrected := apitest.OutsideTaskTakeBody(taker.Issue.Key, run, current.ReadinessRevision, after, "implementer")
	accepted := apitest.DecodeBody[workflowstore.TaskGrant](t, apitest.WantStatus(t, "retake the unlaunched task with the corrected repository",
		source.Call(t, http.MethodPost, path, taker.Daemon, corrected), http.StatusOK))
	if accepted.Attempt == "" || accepted.Attempt == original.Attempt || accepted.Task != original.Task || accepted.TeamRun != original.TeamRun {
		t.Fatalf("corrected Take yielded %+v for original %+v", accepted, original)
	}
	replayed = apitest.DecodeBody[workflowstore.TaskGrant](t, apitest.WantStatus(t, "replay the corrected Take",
		source.Call(t, http.MethodPost, path, taker.Daemon, corrected), http.StatusOK))
	oldAttempt := apitest.TaskAttemptIn(t, read(), original.Attempt)
	if replayed != accepted || oldAttempt.Current || oldAttempt.LatestLaunch() != nil {
		t.Fatalf("correction changed the old unlaunched attempt or replay grant: old=%+v replay=%+v", oldAttempt, replayed)
	}
	worker := taker.Worker(t, "session-corrected-outside-unlaunched")
	selected := apitest.TaskSlotIn(t, read(), task)
	launch := func(attempt string) *http.Request {
		t.Helper()
		return source.RequestFor(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, taker.Daemon,
			report.Binding{BindingID: uuid.NewString(), TeamRun: run, ReadinessRevision: selected.ReadinessRevision, Repository: after, Session: worker.Token})
	}
	apitest.RequireRefused(t, source.Serve(launch(original.Attempt)), http.StatusConflict, "RUN_REPORT_CONFLICT")
	confirmation := apitest.DecodeBody[report.Confirmation](t,
		apitest.WantStatus(t, "confirm the current outside grant in the corrected repository", source.Serve(launch(accepted.Attempt)), http.StatusOK))
	state := apitest.TaskAttemptIn(t, read(), accepted.Attempt)
	if p, saved := confirmation.Placement, state.LatestLaunch(); selected.Attempt != accepted.Attempt ||
		p == nil || p.Repository != after || saved == nil || saved.Session != worker.Token || saved.Placement == nil || *saved.Placement != *p {
		t.Fatalf("confirmation and the current grant disagree: slot=%+v confirm=%+v attempt=%+v", selected, confirmation, state)
	}
}

func TestOutsideReportedTaskRetakesAfterRepositoryAndInputChange(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	seed := testserver.NewDependencyPlanIssue(t, tour, "seed")
	producer := testserver.NewDependencyPlanIssue(t, tour, "work")
	source := testserver.NewDependencyPlanIssue(t, tour, "check")
	const before, after = "acme/source", "acme/corrected"
	for _, repository := range []string{before, after} {
		source.ServeRepositoryRead(repository)
	}
	person := testserver.TourPerson("alice")
	setRepository := func(repository string) {
		t.Helper()
		apitest.WantStatus(t, "correct the source repository", source.Call(t, http.MethodPatch, "", person,
			map[string]string{"repo": repository}), http.StatusOK)
	}
	setRepository(before)
	result := func(rig testserver.DependencyPlanIssue, task, run, session, commit string) string {
		t.Helper()
		slot := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, rig.TaskWorkflowRig).TaskWorkflow, task)
		request := apitest.TakeTaskBody(run, uuid.NewString(), slot.ReadinessRevision)
		request["dependency_inputs"] = slot.DependencyInputs
		path := "/tasks/" + testserver.SelectedDependencyTaskPath(t, rig, task) + "/take"
		grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take the prerequisite", rig.Call(t, http.MethodPost,
			path, rig.Daemon, request), http.StatusOK))
		worker := rig.Worker(t, session)
		binding := rig.Confirm(t, grant.Attempt, run, worker)
		apitest.WantStatus(t, "publish the prerequisite", rig.Submit(t, grant.Attempt, binding, worker,
			report.Facts{Summary: "Produced prerequisite", Commit: commit, Body: "{}"}), http.StatusOK)
		return grant.Attempt
	}
	producerRun := uuid.NewString()
	oldInput := result(producer, "work", producerRun, "session-old-prerequisite", apitest.TaskWorkflowHead)
	apitest.WantStatus(t, "select a task that requires the producer's result", tour.Serve(source.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("check", producer.Need("work")))), http.StatusOK)
	taker, team := testserver.ActiveTaskTeam(t, tour)
	read := func() *workflowstore.TaskWorkflow {
		t.Helper()
		return testserver.ReadDependencyWorkflow(t, source.TaskWorkflowRig).TaskWorkflow
	}
	slot := func() workflowstore.TaskSlot {
		t.Helper()
		return apitest.TaskSlotIn(t, *read(), "check")
	}
	takePath := "/tasks/" + testserver.SelectedDependencyTaskPath(t, source, "check") + "/take"
	take := func(repository string) *http.Request {
		t.Helper()
		selected := slot()
		body := apitest.OutsideTaskTakeBody(taker.Issue.Key, team, selected.ReadinessRevision, repository, "implementer")
		body["dependency_inputs"] = selected.DependencyInputs
		return source.RequestFor(t, http.MethodPost, takePath, taker.Daemon, body)
	}
	old := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take the original outside task", source.Serve(take(before)), http.StatusOK))
	worker := taker.Worker(t, "session-original-outside-report")
	bind := func(attempt, binding, session, repository string) *http.Request {
		t.Helper()
		return source.RequestFor(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, taker.Daemon, report.Binding{
			BindingID: binding, TeamRun: team, Session: session, Repository: repository, ReadinessRevision: slot().ReadinessRevision,
		})
	}
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the original launch", source.Serve(bind(old.Attempt, binding, worker.Token, before)), http.StatusOK)
	priorReport := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "file the original report", source.Submit(t, old.Attempt,
		binding, worker, report.Facts{Summary: "Used the original prerequisite", Commit: apitest.TaskWorkflowHead, Body: "{}"}), http.StatusOK))
	if priorReport.ID == "" || priorReport.Status != report.Accepted {
		t.Fatalf("the original outside report was not accepted: %+v", priorReport)
	}
	setRepository(after)
	result(seed, "seed", uuid.NewString(), "session-new-seed", apitest.TaskWorkflowHead)
	apitest.WantStatus(t, "change the producer's prerequisite", tour.Serve(producer.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("work", seed.Need("seed")))), http.StatusOK)
	newInput := result(producer, "work", producerRun, "session-new-prerequisite", strings.Repeat("2", 40))
	current := slot()
	if newInput == oldInput || current.Attempt != old.Attempt || current.Ready || len(current.DependencyInputs) != 1 ||
		current.DependencyInputs[0].Attempt != newInput {
		t.Fatalf("setup did not change the exact input while leaving the reported launch held: %+v", current)
	}
	apitest.RequireRefused(t, source.Serve(take(after)), http.StatusConflict, "RUN_REPORT_CONFLICT")
	apitest.WantStatus(t, "record the old worker's exact scope end", source.Call(t, http.MethodPut,
		"/runs/"+old.Attempt+"/launches/1/execution", taker.Daemon,
		stoppedOutsideExecution(team, binding, worker.Token, time.Now())), http.StatusOK)
	accepted := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "retake the reported slot with its new input",
		source.Serve(take(after)), http.StatusOK))
	kept := apitest.TaskAttemptIn(t, *read(), old.Attempt)
	next := apitest.TaskAttemptIn(t, *read(), accepted.Attempt)
	if kept.Current || kept.Report == nil || kept.Report.ID != priorReport.ID || kept.LatestLaunch() == nil || !kept.LatestLaunch().Retired ||
		!next.Current || next.Previous != kept.ID || next.TeamRun != team || len(next.Definition.DependencyInputs) != 1 ||
		next.Definition.DependencyInputs[0].Attempt != newInput {
		t.Fatalf("replacement lost the prior report or the current input: prior=%+v next=%+v", kept, next)
	}
	nextWorker := taker.Worker(t, "session-replacement-outside-report")
	confirmation := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the current grant in the corrected repository",
		source.Serve(bind(next.ID, uuid.NewString(), nextWorker.Token, after)), http.StatusOK))
	if confirmation.Placement == nil || confirmation.Placement.Repository != after {
		t.Fatalf("replacement confirmed the wrong placement: %+v", confirmation.Placement)
	}
}
