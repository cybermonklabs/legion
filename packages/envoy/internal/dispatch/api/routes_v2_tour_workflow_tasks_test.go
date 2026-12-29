//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("workflow-tasks", taskWorkflowTourSteps) }

func taskWorkflowTourSteps() []tourStep {
	const issue = "/issues/{key}"
	const task = issue + "/tasks/{task}"
	const launch = issue + "/runs/{run}/launches/{number}"
	steps := []tourStep{{Method: http.MethodGet, Pattern: issue + "/workflow", Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"key": tour.issue(t).Key}, As: tourPerson("alice")}
		}}}
	steps = append(steps, tourStep{Method: http.MethodGet, Pattern: "/projects/{key}/outside-task-grants", Status: http.StatusOK,
		Missing: []tourMissing{{
			Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound,
			As: func(t *testing.T, tour *routeTour, project string) tourCaller {
				return outageByItsDaemon(t, tour, project, nil).As
			},
		}},
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			project := tour.project(t)
			return tourRequest{Path: map[string]string{"key": project}, As: outageByItsDaemon(t, tour, project, nil).As}
		}})
	for _, operation := range []struct{ method, path string }{
		{http.MethodPost, task + "/take"}, {http.MethodPost, task + "/release/close"},
		{http.MethodPost, task + "/release/close-exact"},
		{http.MethodPost, task + "/release/abort"},
		{http.MethodPost, task + "/release/open"}, {http.MethodGet, launch},
		{http.MethodPut, launch + "/execution"},
	} {
		missing := tourMissing{Param: "task", Value: "unwritten", Code: apicode.RunReportMissing}
		if operation.path == launch || operation.path == launch+"/execution" {
			missing = tourMissing{Param: "run", Value: uuid.NewString(), Code: apicode.RunReportMissing}
		}
		steps = append(steps, tourStep{Method: operation.method, Pattern: operation.path, Status: http.StatusOK,
			Missing: []tourMissing{missing}, Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				rig := taskWorkflowRig{routeTour: tour, issue: issue, daemon: outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As}
				rig.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
				team := uuid.NewString()
				request := tourRequest{Path: map[string]string{"key": issue.Key, "task": "work"}, As: rig.daemon}
				if operation.path == task+"/take" {
					request.Body = takeTaskBody(team, uuid.NewString(), rig.revision(t, "work"))
					return request
				}
				attempt := rig.take(t, "work", team)
				if operation.path == launch || operation.path == launch+"/execution" {
					worker := rig.worker(t, "session-"+uuid.NewString())
					binding := rig.confirm(t, attempt, team, worker)
					if operation.path == launch {
						request.As, request.Query = worker, url.Values{"task": {"work"}}
					} else {
						request.Body = map[string]any{"team_run": team, "binding_id": binding, "execution_model": "anthropic/claude-opus-5-5"}
					}
					delete(request.Path, "task")
					request.Path["run"], request.Path["number"] = attempt, "1"
					return request
				}
				body := map[string]string{"team_run": team, "attempt": attempt}
				if operation.path == task+"/release/close" {
					request.Body = body
					return request
				}
				if operation.path == task+"/release/close-exact" {
					request.Body = map[string]any{"team_run": team, "attempt": attempt, "release_id": uuid.NewString(), "expected_launches": []any{}}
					return request
				}
				if operation.path == task+"/release/abort" {
					worker := rig.worker(t, "session-"+uuid.NewString())
					binding := rig.confirm(t, attempt, team, worker)
					id := report.ProjectTaskReleaseIdentity{Operation: 1, TeamRun: team, Attempt: attempt}
					release := id.ReleaseID(issue.Key, taskSlotIn(t, *readDependencyWorkflow(t, rig).TaskWorkflow, "work").Key)
					wantStatus(t, "close the toured task with its exact census",
						rig.call(t, http.MethodPost, "/tasks/work/release/close-exact", rig.daemon, report.TaskExactCloseInput{
							TeamRun: team, Attempt: attempt, ReleaseID: release,
							ExpectedLaunches: []report.TaskExactReleaseLaunch{{Attempt: attempt, Number: 1, BindingID: binding}},
						}), http.StatusOK)
					request.Body = map[string]any{"operation": id.Operation, "team_run": team, "attempt": attempt, "release_id": release,
						"launches": []report.ProjectTaskReleaseLaunch{{Attempt: attempt, Number: 1, BindingID: binding, Session: worker.Token}}}
					return request
				}
				closed := decodeBody[struct {
					ID string `json:"release_id"`
				}](t, wantStatus(t, "close the toured task", rig.call(t, http.MethodPost, "/tasks/work/release/close", rig.daemon, body), http.StatusOK))
				request.Body = map[string]any{"team_run": team, "release_id": closed.ID, "ended": []any{}}
				return request
			}})
	}
	return steps
}

func init() { addTourSteps("prepared-pull-check", preparedPullTourSteps) }

func preparedPullTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodPost, Pattern: "/issues/{key}" + preparedPullRoute, Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			request := outageByItsDaemon(t, tour, legionProjectOf(issue.Key), preparedPullBody(issue.Key))
			request.Path["key"] = issue.Key
			return request
		},
	}}
}
