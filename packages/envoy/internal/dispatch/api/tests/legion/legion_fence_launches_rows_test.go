//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func fenceLaunchRows(t *testing.T) (*fenceRig, *filestest.Memory, []fenceRouteWrite) {
	t.Helper()
	github := &apitest.TourGitHub{Answers: map[string]http.HandlerFunc{}}
	rig, memory := newFenceRowsRig(t, testserver.TestServerOptions{
		App:           &auth.AppConfig{ClientID: "Iv1.fence", PEM: apitest.FixtureAppPEM(t)},
		GithubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.Serve}),
	})

	atFence2 := &testserver.RouteTour{Github: github, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.Header.Get("Authorization"), fenceDaemonTokenOf(fenceTestProject)) {
			r.Header.Set(contracts.LegionEpochHeader, fenceTestProject+"/2")
		}
		rig.Handler.ServeHTTP(w, r)
	})}
	tasksOf := func(issue, daemonOf string) testserver.TaskWorkflowRig {
		return testserver.TaskWorkflowRig{RouteTour: atFence2, Issue: apitest.TourIssue{Key: issue},
			Daemon: testserver.TourCaller{Token: fenceDaemonTokenOf(daemonOf), Broker: rig.caller}}
	}
	launchOf := func(issue, run string) string { return "/api/v2/issues/" + issue + "/runs/" + run + "/launches/1" }
	write := func(method, path string, body any) func(t *testing.T) *http.Request {
		return func(t *testing.T) *http.Request { return rig.daemonWrite(t, method, path, 2, body) }
	}
	file := func(t *testing.T, title string) string {
		t.Helper()
		return apitest.CreatedIssue(t, "file "+title, rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": fenceTestProject, "title": title, "force": true,
		})).Key
	}

	var issue, step string
	begin := func(t *testing.T) {
		t.Helper()
		issue, step = file(t, "the issue of a step"), uuid.NewString()
		apitest.WantStatus(t, "the step at fence 2", rig.Serve(rig.daemonWrite(t, http.MethodPut, "/api/v2/issues/"+issue+"/steps/"+step, 2,
			apitest.ImplementerStart(apitest.DaemonSessionOf(fenceTestProject)))), http.StatusOK)
	}
	bindStep := func(t *testing.T) *http.Request {
		return rig.daemonWrite(t, http.MethodPut, launchOf(issue, step)+apitest.DurableReportBind, 2,
			report.Binding{Session: "ses-a-deposed-implementer", Start: 1, BindingID: uuid.NewString()})
	}
	bindStepWithoutReports := func(t *testing.T) *http.Request {
		return rig.daemonWrite(t, http.MethodPut, launchOf(issue, step), 2,
			report.Binding{Session: "ses-a-deposed-implementer", Start: 1, BindingID: uuid.NewString()})
	}
	bound := func(t *testing.T) {
		t.Helper()
		begin(t)
		apitest.WantStatus(t, "the step's launch at fence 2", rig.Serve(bindStep(t)), http.StatusOK)
	}
	endStep := func(query string) func(t *testing.T) *http.Request {
		return func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodDelete, launchOf(issue, step)+query, 2, nil)
		}
	}

	taken := func(issue string) (string, report.Binding) {
		task := tasksOf(issue, fenceTestProject)
		repo, team := task.ArchitectureRepo(t), uuid.NewString()
		task.ServeRepositoryRead(repo)
		task.SetPlan(t, map[string]any{"id": "work", "role": "implementer", "workspace": "worktree"})
		attempt := task.Take(t, "work", team)
		return attempt, report.Binding{TeamRun: team, BindingID: uuid.NewString(), ReadinessRevision: task.LaunchRevision(t, attempt),
			AgentKey: "implementer", Repository: repo}
	}
	own, misplaced := rig.issues[fenceTestProject], file(t, "the issue whose worker finds another checkout")
	attempt, binding := taken(own)
	misplacedAttempt, misplacedBinding := taken(misplaced)
	withWorker := binding
	withWorker.Session, withWorker.Revision = "ses-a-deposed-task-worker", apitest.ShaOne
	model := "anthropic/claude-opus-5"

	source := rig.issues[fenceOtherProject]
	tasksOf(source, fenceOtherProject).SetPlan(t, map[string]any{"id": "work", "role": "implementer"})
	testserver.SetDefaultRepository(t, rig.Handler, fenceOtherProject, "acme/source")
	team := tasksOf(file(t, "the work of a team on another project's issue"), fenceTestProject)
	teamRun := testserver.ActivateTaskTeam(t, team)
	outside := tasksOf(source, fenceTestProject)
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the other project's task",
		outside.Call(t, http.MethodPost, "/tasks/work/take", outside.Daemon,
			apitest.OutsideTaskTakeBody(team.Issue.Key, teamRun, outside.Revision(t, "work"), "acme/source", "implementer")), http.StatusOK))
	const outsideWorker = "ses-a-deposed-outside-worker"
	outsideBinding := outside.Confirm(t, grant.Attempt, teamRun, testserver.TourBearer(outsideWorker))

	leaves := func(run *string, condition string) func(*testing.T, *httptest.ResponseRecorder) {
		return func(t *testing.T, response *httptest.ResponseRecorder) {
			t.Helper()
			if rows := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where run_id = $1 and launch = 1 and `+condition, *run); rows != 1 {
				t.Errorf("the admitted launch write left %d rows with %s, want one: %s", rows, condition, response.Body.String())
			}
		}
	}
	const launch = "/api/v2/issues/{key}/runs/{run}/launches/{number}"
	return rig, memory, []fenceRouteWrite{
		{route: "PUT " + launch, internal: caseAt("PUT /issues/{key}/runs/{run}/launches/{number}", nil), before: begin, request: bindStep, admitted: leaves(&step, `session = 'ses-a-deposed-implementer' and not retired`)},
		{route: "PUT " + launch, internal: caseAt("PUT /issues/{key}/runs/{run}/launches/{number}", nil), also: "a launch that no durable report is bound to", before: begin, request: bindStepWithoutReports,
			admitted: leaves(&step, `session = 'ses-a-deposed-implementer' and not retired`)},
		{route: "DELETE " + launch, internal: caseAt(launchEnd, map[string]any{"state": "retired"}), before: bound, request: endStep(""), admitted: leaves(&step, `retired`)},
		{route: "DELETE " + launch, also: "a cancel", internal: caseAt(launchEnd, map[string]any{"state": "cancelled"}), before: bound, request: endStep("?cancel=true"), admitted: leaves(&step, `retired`)},
		{route: "DELETE " + launch, also: "a downgrade's retirement", internal: caseAt(launchEnd, map[string]any{"state": "sealed"}), before: bound, request: endStep("?downgrade=true"), admitted: leaves(&step, `retired`)},
		{route: "DELETE " + launch, also: "a downgrade's seal of an absent launch", internal: caseAt(launchEnd, map[string]any{"state": "sealed"}), before: begin, request: endStep("?downgrade=true"),
			admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
				if seals := apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launch_seals where run_id = $1 and launch = 1`, step); seals != 1 {
					t.Errorf("the admitted downgrade left %d seals of the absent launch, want one: %s", seals, response.Body.String())
				}
			}},
		{route: "PUT " + launch, internal: caseAt("PUT /issues/{key}/runs/{run}/launches/{number}", nil), also: "a task's launch", request: write(http.MethodPut, launchOf(own, attempt)+apitest.DurableReportBind, binding),
			admitted: leaves(&attempt, `binding_id is not null and placement->>'repository_id' is not null and not retired`)},
		{route: "PUT " + launch, internal: caseAt("PUT /issues/{key}/runs/{run}/launches/{number}", nil), also: "a task launch's worker", request: write(http.MethodPut, launchOf(own, attempt)+apitest.DurableReportBind, withWorker),
			admitted: leaves(&attempt, `session = 'ses-a-deposed-task-worker' and not retired`)},
		{route: "PUT " + launch + "/execution", internal: caseAt("PUT /issues/{key}/runs/{run}/launches/{number}", nil), request: write(http.MethodPut, launchOf(own, attempt)+"/execution",
			report.LaunchExecution{TeamRun: binding.TeamRun, BindingID: binding.BindingID, ExecutionModel: &model}),
			admitted: leaves(&attempt, `execution_model = 'anthropic/claude-opus-5'`)},
		{route: "DELETE " + launch, also: "a checkout mismatch", internal: fenceCase{launchEnd, func(request *http.Request) map[string]any {
			return map[string]any{"state": report.CheckoutMismatch, "binding_id": request.Header.Get("X-Dispatch-Task-Binding")}
		}}, before: func(t *testing.T) {
			apitest.WantStatus(t, "the task's launch at fence 2", rig.Serve(rig.daemonWrite(t, http.MethodPut,
				launchOf(misplaced, misplacedAttempt)+apitest.DurableReportBind, 2, misplacedBinding)), http.StatusOK)
		}, request: func(t *testing.T) *http.Request {
			request := rig.daemonWrite(t, http.MethodDelete, launchOf(misplaced, misplacedAttempt)+"?result="+report.CheckoutMismatch, 2, nil)
			request.Header.Set("X-Dispatch-Task-Binding", misplacedBinding.BindingID)
			return request
		}, admitted: leaves(&misplacedAttempt, `retired and end_result = 'checkout_mismatch'`)},
		{route: "PUT " + launch + "/execution", also: "the end of another project's launch", internal: caseAt(launchEnd, map[string]any{"state": "stopped"}), request: write(http.MethodPut,
			launchOf(source, grant.Attempt)+"/execution", report.LaunchExecution{TeamRun: teamRun, BindingID: outsideBinding,
				ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: outsideWorker, Generation: 1, At: apitest.StepEnd}}),
			admitted: leaves(&grant.Attempt, `scope_end->>'kind' = 'stopped' and ended_at is not null`)},
	}
}
