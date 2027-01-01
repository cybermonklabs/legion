//go:build testhooks

package routes_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
)

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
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
	"POST /api/v2/issues/{key}/tasks/{task}/release/close":   {postCall: noObject},
	"POST /api/v2/issues/{key}/tasks/{task}/release/open":    {postCall: noObject},
	"POST /api/v2/issues/{key}/tasks/{task}/take":            {postCall: noObject},
	"POST /api/v2/issues/{key}/workflow/prepared-pull-check": {postCall: noObject},
	"POST /api/v2/issues/{key}/handoffs":                     {postCall: noObject},
	"POST /api/v2/handoffs":                                  {postCall: noObject},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/agents/{session_id}/unsubscribe-requests": {
		{Name: "a session_id that is no session id", Change: refusalPath("session_id", "no session"), Code: apicode.InvalidSessionID},
		{Name: "a person's cookie", Change: refusalAsBob, Code: apicode.SessionScope},
		{Name: "a credential proving a session, naming another in session=", Change: refusalQuery("session", "ses_other"), Code: apicode.ActorSessionMismatch},
	},
	"PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report": {
		{Name: "a malformed event_id", Change: refusalPath("event_id", "dispatch-007"), Code: apicode.UnsubscribeRequestNotFound},
		{Name: "a person's cookie", Change: refusalAsBob, Code: apicode.SessionScope},
	},
	apitest.OutsideTaskGrantsReadRow: {
		{Name: "another project's proven daemon", Change: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) testserver.TourRequest {
			request.As = testserver.OutageByItsDaemon(t, tour, tour.Project(t), nil).As
			return request
		}, Code: apicode.RunReportForbidden},
		{Name: "a key of no project, whose daemon the caller cannot prove: the caller rule refuses before the project is read",
			Change: refusalPath("key", "NOPE"), Code: apicode.RunReportForbidden},
	},
	"POST /api/v2/issues/{key}/workflow/prepared-pull-check": {
		{Name: "a key of no issue, whose project's daemon the caller cannot prove: the caller rule refuses before the issue is read",
			Change: refusalPath("key", "NOPE-404"), Code: apicode.RunReportForbidden},
	},
	"PUT /api/v2/issues/{key}/steps/{id}/experiment": {
		{Name: "an experiment outside the daemon's rule for names", Change: refusalBody("experiment", "Not A Name"), Code: apicode.StepInput},
		{Name: "a variant without its experiment", Change: refusalBody("experiment", nil), Code: apicode.StepInput},
		{Name: "neither the experiment nor the variant", Change: refusalWithoutExperiment, Code: apicode.StepInput},
		{Name: "a writer other than the issue's daemon", Change: refusalBody("actor", map[string]any{"kind": "session", "id": core.LegionDaemonSessionPrefixForTest + "OTHER"}), Code: apicode.StepWriter},
		{Name: "an id whose record is a run of another issue", Change: refusalStepOfAnotherIssue, Code: apicode.StepOtherIssue},
	},
	"PUT /api/v2/issues/{key}/steps/{id}/commit-set": {
		{Name: "a start_commit that is no whole commit id", Change: refusalBody("start_commit", apitest.HeadX[:39]), Code: apicode.StepInput},
		{Name: "a fix_check of a run named a retro", Change: refusalBody("kind", "retro"), Code: apicode.StepInput},
		{Name: "a writer other than the issue's daemon", Change: refusalBody("actor", map[string]any{"kind": "session", "id": core.LegionDaemonSessionPrefixForTest + "OTHER"}), Code: apicode.StepWriter},
		{Name: "an id whose record is a run of another issue", Change: refusalStepOfAnotherIssue, Code: apicode.StepOtherIssue},
	},
	"GET /api/v2/issues/{key}/handoffs/bodies": {
		{Name: "an empty id", Change: refusalQueryReplaced("ids", ","), Code: apicode.InvalidQuery},
		{Name: "an id that is no uuid", Change: refusalQueryReplaced("ids", "not-a-uuid"), Code: apicode.HandoffIDInput},
	},
	"GET /api/v2/handoffs": {
		{Name: "an empty id", Change: refusalQueryReplaced("ids", ","), Code: apicode.InvalidQuery},
		{Name: "an id that is no uuid", Change: refusalQueryReplaced("ids", "not-a-uuid"), Code: apicode.HandoffIDInput},
		{Name: "an issue that does not exist", Change: refusalQueryReplaced("issue", "CORE-404"), Code: apicode.IssueNotFound},
	},
	"POST /api/v2/handoffs": {
		{Name: "a body past its byte bound", Change: refusalBody("body", strings.Repeat("a", contracts.DispatchHandoffBodyMax+1)), Code: apicode.CapExceededTooLarge},
	},
	"POST /api/v2/issues/{key}/handoffs": {
		{Name: "a body past its byte bound", Change: refusalBody("body", strings.Repeat("a", contracts.DispatchHandoffBodyMax+1)), Code: apicode.CapExceededTooLarge},
	},
	"GET /api/v2/projects/{key}/plans": {
		{Name: "a from that is not before its to", Change: refusalReversedWindow, Code: apicode.InvalidQuery},
	},
	"POST /api/v2/projects/{key}/legion-outages": {
		{Name: "an action that is neither join nor end", Change: refusalBody("action", "pause"), Code: apicode.InvalidBody},
		{Name: "a start error past its comment's block bound", Change: refusalBody("last_error", strings.Repeat("x", contracts.DispatchBlockUnits+1)), Code: apicode.CapExceeded},
		{Name: "a start error that holds an ask block", Change: refusalBody("last_error", "\n\n:::ask{urgency=\"med\"}\nWhich one?\n:::"), Code: apicode.DecisionBlockInBody},
		{Name: "a second end of an ended item", Change: refusalOutageEndedAgain, Code: apicode.IssueClosed},
	},
})

var _ = apitest.AppendRows(&callerDaemonMounts, "callerDaemonMounts", apitest.Itself, []string{
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v2/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
	"PUT /api/v2/issues/{key}/steps/{id}/experiment",
	"PUT /api/v2/issues/{key}/steps/{id}/rating",
})

var _ = apitest.AppendRows(&callerIssuePlanMounts, "callerIssuePlanMounts", apitest.Itself, []string{
	"PUT /api/v2/issues/{key}/plans/{id}",
})

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// A full member who does not see the private project is told that it does not exist.
	"PUT /api/v1/projects/{key}/legion/daemon",
	"DELETE /api/v1/projects/{key}/legion/daemon",
	"PUT /api/v2/projects/{key}/legion/daemon",
	"DELETE /api/v2/projects/{key}/legion/daemon",
	// They admit the session that the request names, on its own token, and no other caller.
	"GET /api/internal/agents/{session_id}/task",
	"PUT /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report",
	"GET /api/v2/issues/{key}/runs/{run}/launches/{number}",
	"PUT /api/v2/issues/{key}/runs/{run}/reports",
	"PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement",
})

var _ = everySettingsWriteByModule.Add("everySettingsWriteByModule", map[string]func(project string) []settingsWrite{
	"legion": func(project string) []settingsWrite {
		actor := settingsActor()
		v1 := "/api/v1/projects/" + project
		v2 := "/api/v2/projects/" + project
		return []settingsWrite{
			{"v1 legion daemon", http.MethodPut, v1 + "/legion/daemon", map[string]any{"state_url": "http://daemon.example:8080", "actor": actor}, http.StatusOK},
			{"v1 legion daemon removal", http.MethodDelete, v1 + "/legion/daemon", map[string]any{"actor": actor}, http.StatusNoContent},
			{"v2 legion daemon", http.MethodPut, v2 + "/legion/daemon", map[string]any{"state_url": "http://daemon.example:8081", "actor": actor}, http.StatusOK},
			{"v2 legion daemon removal", http.MethodDelete, v2 + "/legion/daemon", map[string]any{"actor": actor}, http.StatusNoContent},
		}
	},
})

var _ = callerWriteRows.Add("callerWriteRows", map[string]callerWrite{
	reportWriteRow: func(t *testing.T, tour *testserver.RouteTour) callerSend {
		t.Helper()
		made := callerTourWrites(testserver.TourSteps())[reportWriteRow].Setup(t, tour)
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

var _ = callerRequestRows.Add("callerRequestRows", map[string]callerRequest{
	"POST /api/v2/issues/{key}/tasks/{task}/take":                     callerTaskWrite,
	"POST /api/v2/issues/{key}/tasks/{task}/release/close":            callerTaskWrite,
	"POST /api/v2/issues/{key}/tasks/{task}/release/open":             callerTaskWrite,
	"PUT /api/v2/issues/{key}/runs/{run}/launches/{number}/execution": callerTaskWrite,
	"PUT /api/v2/issues/{key}/workflow/waits/{id}":                    callerWorkflowWait,
	"PUT /api/v2/issues/{key}/workflow/waits/{id}/acknowledgement":    callerWorkflowWait,
	"PUT /api/v2/issues/{key}/workflow/import":                        callerWorkflowImport,
	"PUT /api/v2/issues/{key}/workflow/import/continuation":           callerWorkflowImport,
})

var _ = callerRequestChanges.Add("callerRequestChanges", map[string]func(callerRequest) callerRequest{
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

func callerWorkflowImport(_ *testing.T, w *callerWorld, mount callerMount) func(*testing.T) callerBuilt {
	return w.writesBuild(mount, func(t *testing.T) callerSend {
		t.Helper()
		issue := w.tour.Issue(t)
		send := callerSend{method: mount.method, target: "/api/v2/issues/" + issue.Key + "/workflow/import"}
		switch mount.Name() {
		case "PUT /api/v2/issues/{key}/workflow/import":
			send.body = taskImportBody()
		case "PUT /api/v2/issues/{key}/workflow/import/continuation":
			send.target += "/continuation"
			send.body = taskImportContinuationBody(t, testserver.TaskWorkflowRig{RouteTour: w.tour, Issue: issue,
				Daemon: testserver.OutageByItsDaemon(t, w.tour, core.LegionProjectOfForTest(issue.Key), nil).As})
		default:
			t.Fatalf("no workflow import fixture for %s", mount.Name())
		}
		return send
	})
}

func taskImportBody() map[string]any {
	return map[string]any{
		"import_id": uuid.NewString(),
		"plan": map[string]any{"id": uuid.NewString(), "source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "check", "role": "tester", "merges": false}}},
		"attempts": []map[string]any{{"id": uuid.NewString(), "task": "check", "team_run": uuid.NewString(), "current": true}},
	}
}

func taskImportContinuationBody(t *testing.T, rig testserver.TaskWorkflowRig) map[string]any {
	t.Helper()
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
	run := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")), []byte(rig.Issue.Key+"/1/default/step/2/1"))
	rig.WriteStep(t, rig.Issue, run.String(), apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(core.LegionProjectOfForTest(rig.Issue.Key))),
		map[string]any{"role": "tester", "type": "testing", "agent": agent}))
	launch := map[string]any{"number": 1, "session": worker.Token, "binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(),
		"agent_key": agent, "placement": map[string]any{"workspace": "issue", "place_key": "legion/" + rig.Issue.Key, "revision": apitest.TaskWorkflowHead}}
	return map[string]any{"import_id": imported, "plan_id": plan, "generation": 1, "start": 1, "attempt": map[string]any{
		"id": run.String(), "task": "default", "team_run": team, "current": true, "role": "tester", "type": "testing",
		"legacy_task": "default", "legacy_place": 2, "started_at": apitest.StepStart, "launches": []map[string]any{launch},
	}}
}

// Every build must sign with the same key: the server keeps the broker's answer for a token for 8
// seconds, and refuses a second key for that session as BROKER_TOKEN_KEY_MISMATCH.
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
				body: legion.WorkflowWaitAcknowledgementForTest{AnswerEvent: answer.ID, Disposition: "received"}}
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
