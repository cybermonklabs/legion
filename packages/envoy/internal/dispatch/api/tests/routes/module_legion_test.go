//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = apitest.AddRows(routesNoSeedAnswers, "routesNoSeedAnswers", map[string]string{
	"GET /api/v2/agents/{session_id}/unsubscribe-requests": "a session's bearer credential, which the probe's person is not",
	"GET /api/v2/handoffs/{id}":                            "a handoff",
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]v2CreateCall{
	"POST /api/v2/issues/{key}/parent-approvals": {
		postCall: postCall{succeeds: true},
		sendPrepared: func(t *testing.T, rig *testserver.StoreWriterRig, fixture everyKindFixture, method, pattern string) *httptest.ResponseRecorder {
			t.Helper()
			request, _ := testserver.ParentApprovalCreateRequest(t, rig.Handler, fixture.issue, rig.Broker.Says)
			path := strings.Replace(pattern, "{key}", request.Path["key"], 1)
			response := httptest.NewRecorder()
			rig.Handler.ServeHTTP(response, request.As.Broker.Presenting(t, method, path, request.As.Token, request.Body))
			apitest.RequireTaken(t, "record a new parent approval", response, http.StatusCreated)
			return response
		},
	},
	"POST /api/v2/projects/{key}/legion-outages": {
		postCall: postCall{succeeds: true, body: map[string]any{
			"action": "join", "item": 1, "effect": 1, "kind": "step",
			"subject": "LOCK-1/a/1/tester/1", "episode": 1, "last_error": "launch refused",
		}},
		daemon: true,
	},
})

var _ = apitest.AppendRows(&callerDaemonMounts, []string{
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v1/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
	"PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v2/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
	"PUT /api/v2/issues/{key}/steps/{id}/experiment",
	"PUT /api/v2/issues/{key}/steps/{id}/rating",
})

var _ = apitest.AppendRows(&callerIssuePlanMounts, []string{
	"PUT /api/v2/issues/{key}/plans/{id}",
})

var _ = apitest.AddRows(routeProbeQueriesByModule, "routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"legion": func(owned crossProject) map[string]string {
		return map[string]string{
			"GET /api/v2/workflow-changes":                   url.Values{"day": {"2026-12-07"}}.Encode(),
			"GET /api/v2/design-gate-changes":                url.Values{"day": {"2026-12-07"}}.Encode(),
			"GET /api/v1/projects/{key}/legion/observations": routeProbeSearchedWindow(),
			"GET /api/v2/projects/{key}/legion/observations": routeProbeSearchedWindow(),
		}
	},
})

var _ = apitest.AddRows(callerWriteRows, "callerWriteRows", map[string]callerWrite{
	reportWriteRow: func(t *testing.T, tour *testserver.RouteTour) callerSend {
		t.Helper()
		made := callerTourWrites()[reportWriteRow].Setup(t, tour)
		bound, err := tour.Database.Pool.Exec(context.Background(), `update workflow_run_launches set session = $2 where run_id = $1::uuid`, made.Path["run"], apitest.TourSession)
		if err != nil || bound.RowsAffected() != 1 {
			t.Fatalf("bind the launch of the run %s to %s: %v (%v)", made.Path["run"], apitest.TourSession, bound, err)
		}
		return callerSend{target: callerFilled(t, strings.TrimPrefix(reportWriteRow, "PUT "), made.Path, nil), body: made.Body}
	},
	"PUT /api/v1/projects/{key}/legion/daemon": func(t *testing.T, tour *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v1/projects/" + tour.ProjectOf(t, tour.Issue(t)) + "/legion/daemon", body: callerDaemonBody()}
	},
	"DELETE /api/v1/projects/{key}/legion/daemon": func(t *testing.T, tour *testserver.RouteTour) callerSend {
		key := tour.ProjectOf(t, tour.Issue(t))
		if put := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v1/projects/"+key+"/legion/daemon", callerDaemonBody(), "alice"); put.Code != http.StatusOK {
			t.Fatalf("name %s's Legion daemon: status=%d body=%s", key, put.Code, apitest.CutBody(put.Body.String()))
		}
		return callerSend{target: "/api/v1/projects/" + key + "/legion/daemon"}
	},
	"PUT /api/v2/projects/{key}/legion/daemon": func(t *testing.T, tour *testserver.RouteTour) callerSend {
		return callerSend{target: "/api/v2/projects/" + tour.ProjectOf(t, tour.Issue(t)) + "/legion/daemon", body: callerDaemonBody()}
	},
	"DELETE /api/v2/projects/{key}/legion/daemon": func(t *testing.T, tour *testserver.RouteTour) callerSend {
		key := tour.ProjectOf(t, tour.Issue(t))
		if put := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v1/projects/"+key+"/legion/daemon", callerDaemonBody(), "alice"); put.Code != http.StatusOK {
			t.Fatalf("name %s's Legion daemon: status=%d body=%s", key, put.Code, apitest.CutBody(put.Body.String()))
		}
		return callerSend{target: "/api/v2/projects/" + key + "/legion/daemon"}
	},
})

var _ = apitest.AddRows(callerRequestRows, "callerRequestRows", map[string]callerRequest{
	"POST /api/v2/issues/{key}/tasks/{task}/take":                     callerTaskWrite,
	"POST /api/v2/issues/{key}/tasks/{task}/release/close":            callerTaskWrite,
	"POST /api/v2/issues/{key}/tasks/{task}/release/open":             callerTaskWrite,
	"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/execution": callerTaskWrite,
	"PUT /api/v2/issues/{key}/workflow/waits/{id}":                    callerWorkflowWait,
	"PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement":    callerWorkflowWait,
	// Red control: drop one of these entries and callerRequests fails on the missing mount; make
	// importTaskWorkflow or continueTaskImport refuse the caller its fixture proves (the project's
	// daemon) and callerUnadmittedProblems names the mount. The wait mounts are added above.
	"PUT /api/v2/issues/{key}/workflow/import":              callerWorkflowImport,
	"PUT /api/v2/issues/{key}/workflow/import/continuation": callerWorkflowImport,
})

var _ = apitest.AddRows(callerRequestChanges, "callerRequestChanges", map[string]func(callerRequest) callerRequest{
	"POST /api/v2/issues/{key}/parent-approvals": func(build callerRequest) callerRequest {
		return func(t *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
			made := build(t, w, m)
			return func(t *testing.T) callerBuilt {
				built := made(t)
				child := m.pathValue(built.send.target, "{key}")
				w.holdParentArchitect(t, child, w.session)
				return built
			}
		}
	},
})

func callerTaskWrite(_ *testing.T, w *callerWorld, mount callerMount) func(*testing.T) callerBuilt {
	return w.writesBuild(mount, func(t *testing.T) callerSend {
		t.Helper()
		issue := w.tour.Issue(t)
		rig := testserver.TaskWorkflowRig{RouteTour: w.tour, Issue: issue,
			Daemon: testserver.OutageByItsDaemon(t, w.tour, core.LegionProjectOfForTest(issue.Key), nil).As}
		const task = "write-probe"
		rig.SetPlan(t, map[string]any{"id": task, "role": "implementer"})
		team := uuid.NewString()
		send := callerSend{method: mount.method, target: "/api/v2/issues/" + issue.Key}
		switch mount.Name() {
		case "POST /api/v2/issues/{key}/tasks/{task}/take":
			send.target += "/tasks/" + task + "/take"
			send.body = apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, task))
		case "POST /api/v2/issues/{key}/tasks/{task}/release/close":
			send.target += "/tasks/" + task + "/release/close"
			send.body = map[string]any{"team_run": team, "attempt": rig.Take(t, task, team)}
		case "POST /api/v2/issues/{key}/tasks/{task}/release/open":
			attempt := rig.Take(t, task, team)
			close := apitest.WantStatus(t, "close task for the caller's release", rig.Call(t, http.MethodPost,
				"/tasks/"+task+"/release/close", rig.Daemon, map[string]any{"team_run": team, "attempt": attempt}), http.StatusOK)
			release := apitest.DecodeBody[struct {
				ReleaseID string `json:"release_id"`
			}](t, close).ReleaseID
			if release == "" {
				t.Fatalf("fixture task closed without a release id: %s", close.Body.String())
			}
			send.target += "/tasks/" + task + "/release/open"
			send.body = map[string]any{"team_run": team, "release_id": release, "ended": []any{}}
		case "PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/execution":
			attempt := rig.Take(t, task, team)
			binding := rig.Confirm(t, attempt, team, testserver.TourCaller{Token: w.session})
			send.target += "/runs/" + attempt + "/launches/1/execution"
			send.body = map[string]any{"team_run": team, "binding_id": binding, "execution_model": "observed-model"}
		default:
			t.Fatalf("no task write fixture for %s", mount.Name())
		}
		return send
	})
}

// callerWorkflowImport sends the cutover import writes as task_cutover_atomic_import_test.go sends
// them. The caller "daemon", the issue's proven project daemon, is the one caller mutateTask and
// the handler's provesProjectDaemon(workflow.Project) admit.
func callerWorkflowImport(_ *testing.T, w *callerWorld, mount callerMount) func(*testing.T) callerBuilt {
	return w.writesBuild(mount, func(t *testing.T) callerSend {
		t.Helper()
		issue := w.tour.Issue(t)
		send := callerSend{method: mount.method, target: "/api/v2/issues/" + issue.Key + "/workflow/import"}
		switch mount.Name() {
		case "PUT /api/v2/issues/{key}/workflow/import":
			send.body = map[string]any{
				"import_id": uuid.NewString(),
				"plan": map[string]any{"id": uuid.NewString(), "source": "default", "generation": 1,
					"tasks": []map[string]any{{"id": "check", "role": "tester", "merges": false}}},
				"attempts": []map[string]any{{"id": uuid.NewString(), "task": "check", "team_run": uuid.NewString(), "current": true}},
			}
		case "PUT /api/v2/issues/{key}/workflow/import/continuation":
			rig := testserver.TaskWorkflowRig{RouteTour: w.tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, w.tour, core.LegionProjectOfForTest(issue.Key), nil).As}
			team, plan, imported := uuid.NewString(), uuid.NewString(), uuid.NewString()
			apitest.CheckImportReceipt(t, rig.Call(t, http.MethodPut, "/workflow/import", rig.Daemon, map[string]any{
				"import_id": imported,
				"plan": map[string]any{"id": plan, "source": "default", "generation": 1,
					"tasks": []map[string]any{{"id": "build", "role": "implementer", "merges": false},
						{"id": "default", "role": "tester", "type": "testing", "merges": false}}},
				"attempts": []map[string]any{{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true}},
			}), imported, plan, 1)
			worker := rig.Worker(t, "session-0123456789abcdef")
			const agent = "legion-leg-leg-1-tester"
			run := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")), []byte(issue.Key+"/1/default/step/2/1"))
			rig.WriteStep(t, issue, run.String(), apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(issue.Key))),
				map[string]any{"role": "tester", "type": "testing", "agent": agent}))
			launch := map[string]any{"number": 1, "session": worker.Token, "binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(),
				"agent_key": agent, "placement": map[string]any{"workspace": "issue", "place_key": "legion/" + issue.Key, "revision": apitest.TaskWorkflowHead}}
			send.target += "/continuation"
			send.body = map[string]any{"import_id": imported, "plan_id": plan, "generation": 1, "start": 1, "attempt": map[string]any{
				"id": run.String(), "task": "default", "team_run": team, "current": true, "role": "tester", "type": "testing",
				"legacy_task": "default", "legacy_place": 2, "started_at": apitest.StepStart, "launches": []map[string]any{launch},
			}}
		default:
			t.Fatalf("no workflow import fixture for %s", mount.Name())
		}
		return send
	})
}

// callerWorkflowWait sends the ask wait writes as workflow_people_test.go sends them. The issue's
// architect is the world's session, the one session-own presents, which writeWorkflowWait alone
// admits. The fixture opens the ask with the token session-own presents, signed with the world's
// key (sessionCaller, w.key). It must not bind the session's name to a new key on each build as
// peopleSession does: the server keeps the broker's answer for a token for 8 seconds, so the next
// build's proof is checked against the earlier key and refused BROKER_TOKEN_KEY_MISMATCH.
func callerWorkflowWait(_ *testing.T, w *callerWorld, mount callerMount) func(*testing.T) callerBuilt {
	return w.writesBuild(mount, func(t *testing.T) callerSend {
		t.Helper()
		issue := w.tour.Issue(t)
		token := w.sessionCaller(w.session, callerTarget{project: core.LegionProjectOfForTest(issue.Key)})
		f := testserver.PeopleReviewFixtureFor(t, w.tour, issue, w.session, testserver.TourCaller{Token: token, Broker: w.key})
		if strings.HasSuffix(mount.pattern, "/acknowledgement") {
			ask, wait := f.Wait(t)
			f.Answer(t, ask, f.Person, "Ship the release branch.", nil)
			answer := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.answered")
			return callerSend{method: mount.method, target: f.Path + "/workflow/waits/" + wait + "/acknowledgement",
				body: api.WorkflowWaitAcknowledgementForTest{AnswerEvent: answer.ID, Disposition: "received"}}
		}
		ask := f.Open(t)
		opened := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.opened")
		return callerSend{method: mount.method, target: f.Path + "/workflow/waits/" + uuid.NewString(),
			body: map[string]any{"ask_id": ask.ID, "ask_revision": opened.Seq}}
	})
}

func callerDaemonBody() map[string]any {
	return map[string]any{"state_url": "http://legion-tour.example:13370"}
}
