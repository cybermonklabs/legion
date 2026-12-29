//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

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

func init() { addTourSteps("workflow-import", workflowImportTourSteps) }

func workflowImportTourSteps() []tourStep {
	const workflowImport = "/issues/{key}/workflow/import"
	importRig := func(t *testing.T, tour *routeTour) taskWorkflowRig {
		issue := tour.issue(t)
		return taskWorkflowRig{routeTour: tour, issue: issue,
			daemon: outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As}
	}
	return []tourStep{
		{Method: http.MethodPut, Pattern: workflowImport, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				rig := importRig(t, tour)
				return tourRequest{Path: map[string]string{"key": rig.issue.Key}, As: rig.daemon, Body: map[string]any{
					"import_id": uuid.NewString(),
					"plan": map[string]any{
						"id": uuid.NewString(), "source": "default", "generation": 1,
						"tasks": []map[string]any{{"id": "check", "role": "tester", "merges": false}},
					},
					"attempts": []map[string]any{{
						"id": uuid.NewString(), "task": "check", "team_run": uuid.NewString(), "current": true,
					}},
				}}
			}},
		{Method: http.MethodPut, Pattern: workflowImport + "/continuation", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				rig := importRig(t, tour)
				key := rig.issue.Key
				team, plan, imported := uuid.NewString(), uuid.NewString(), uuid.NewString()
				checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, map[string]any{
					"import_id": imported,
					"plan": map[string]any{
						"id": plan, "source": "default", "generation": 1,
						"tasks": []map[string]any{
							{"id": "build", "role": "implementer", "merges": false},
							{"id": "default", "role": "tester", "type": "testing", "merges": false},
						},
					},
					"attempts": []map[string]any{{
						"id": uuid.NewString(), "task": "build", "team_run": team, "current": true,
					}},
				}), imported, plan, 1)
				worker := rig.worker(t, "session-"+uuid.NewString())
				const agent = "legion-leg-leg-1-tester"
				run := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")),
					[]byte(key+"/1/default/step/2/1"))
				rig.writeStep(t, rig.issue, run.String(), withFields(implementerStart(daemonSessionOf(legionProjectOf(key))),
					map[string]any{"role": "tester", "type": "testing", "agent": agent}))
				return tourRequest{Path: map[string]string{"key": key}, As: rig.daemon, Body: map[string]any{
					"import_id": imported, "plan_id": plan, "generation": 1, "start": 1,
					"attempt": map[string]any{
						"id": run.String(), "task": "default", "team_run": team, "current": true,
						"role": "tester", "type": "testing", "legacy_task": "default", "legacy_place": 2,
						"started_at": stepStart,
						"launches": []map[string]any{{
							"number": 1, "session": worker.Token,
							"binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(), "agent_key": agent,
							"placement": map[string]any{
								"workspace": "issue", "place_key": "legion/" + key, "revision": taskWorkflowHead,
							},
						}},
					},
				}}
			}},
	}
}

func init() { addTourSteps("workflow-waits", workflowWaitTourSteps) }

func workflowWaitTourSteps() []tourStep {
	const wait = "/issues/{key}/workflow/waits/{id}"
	reviewFixture := func(t *testing.T, tour *routeTour) peopleReviewFixture {
		issue := tour.issue(t)
		session := "session-" + uuid.NewString()
		return peopleReviewFixtureFor(t, tour, issue, session, peopleSession(t, tour, issue, session))
	}
	return []tourStep{
		{Method: http.MethodPut, Pattern: wait, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				f := reviewFixture(t, tour)
				ask := f.open(t)
				opened := peopleAskEvent(t, tour, f.issue.Key, ask.ID, "ask.opened")
				return tourRequest{Path: map[string]string{"key": f.issue.Key, "id": uuid.NewString()}, As: f.architect,
					Body: map[string]any{"ask_id": ask.ID, "ask_revision": opened.Seq}}
			}},
		{Method: http.MethodPut, Pattern: wait + "/acknowledgement", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				f := reviewFixture(t, tour)
				ask, declared := f.wait(t)
				f.answer(t, ask, f.person, "Ship the release branch.", nil)
				answer := peopleAskEvent(t, tour, f.issue.Key, ask.ID, "ask.answered")
				return tourRequest{Path: map[string]string{"key": f.issue.Key, "id": declared}, As: f.architect,
					Body: workflowWaitAcknowledgement{AnswerEvent: answer.ID, Disposition: "received"}}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.WorkflowWaitMissing}}},
	}
}
