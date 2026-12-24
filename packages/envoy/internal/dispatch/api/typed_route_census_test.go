package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/engineevent"
)

const (
	censusEngineEvents  = "GET /api/v2/engine/events"
	censusWorkRecord    = "GET /api/v2/issues/{key}/work-record"
	censusRuntimeHandle = "GET /api/v2/runtime-handles/{handle}"
	censusWorkArchitect = "census-work-architect"
	censusWorkBrief     = "Read this **stored brief** through the project's runtime."
)

type typedRouteFixture struct {
	issue, handle, requestID string
}

func censusDaemonToken(project string) string { return "census-daemon-" + project }

func censusRuntimeToken(project string) string { return "census-runtime-" + project }

func censusReadToken(route, project string) string {
	switch route {
	case censusEngineEvents:
		return censusDaemonToken(project)
	case censusRuntimeHandle:
		return censusRuntimeToken(project)
	default:
		return ""
	}
}

func seedCensusProjectTokens(rig *brokerTokenRig, caller *brokerCaller, project string) {
	rig.broker.Says(censusDaemonToken(project), liveDaemonTokenOf(caller.jkt, project))
	runtime := liveNamedToken(caller.jkt)
	runtime.Session, runtime.Scope, runtime.Projects = cipheroauth.LegionRuntimeSessionPrefix+project, cipheroauth.ScopeLegionRuntime, []string{project}
	rig.broker.Says(censusRuntimeToken(project), runtime)
}

func seedTypedRouteFixture(t *testing.T, rig *brokerTokenRig, caller *brokerCaller, project string) typedRouteFixture {
	t.Helper()
	seedCensusProjectTokens(rig, caller, project)
	architect := liveNamedToken(caller.jkt)
	architect.Session, architect.Projects = censusWorkArchitect, []string{project}
	rig.broker.Says(censusWorkArchitect, architect)
	issue := createdIssue(t, "create a typed route fixture", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "Run the typed route census", "force": true}, "alice")).Key
	requireTaken(t, "write an engine event for the typed route fixture", dispatchRequest(t, rig.handler,
		http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "todo"}, "alice"), http.StatusOK)
	var revision int64
	if err := rig.database.Pool.QueryRow(t.Context(), `
		with claimed as (
			update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now()
			where key = $1 returning key, last_seq
		), state as (
			insert into issue_engine_state (issue_key, mode) select key, 'a2' from claimed
			on conflict (issue_key) do update set mode = excluded.mode
		)
		select last_seq from claimed`, issue, censusWorkArchitect).Scan(&revision); err != nil {
		t.Fatalf("install the typed route fixture's architect: %v", err)
	}
	body := workLedgerBody(revision)
	body["actions"] = []any{map[string]any{
		"action_id": uuid.NewString(), "kind": "session_request", "task_id": "implement",
		"role": "implementer", "model": nil, "work_label": "Implement", "agent_key": nil,
		"brief": censusWorkBrief, "inputs": []string{},
		"checkout": map[string]any{"repo": "acme/widgets", "ref": "main", "commit": nil, "base": nil, "copy_key": nil, "pod_key": nil},
	}}
	created := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/work-record/decisions", censusWorkArchitect, body))
	requireTaken(t, "the architect creates a runtime handle", created, http.StatusOK)
	answer := decodeBody[engineevent.EngineHTTPAnswer](t, created)
	var result engineevent.EngineRequestWorkDecisionResult
	if answer.Answer != "committed" || json.Unmarshal(answer.Result, &result) != nil || len(result.Actions) != 1 {
		t.Fatalf("the architect's decision did not commit one action: %s", created.Body.String())
	}
	action := result.Actions[0]
	if action.RequestID == nil || *action.RequestID == "" || action.RuntimeHandle == nil || *action.RuntimeHandle == "" {
		t.Fatalf("the architect's decision did not return a work request and handle: %s", created.Body.String())
	}
	return typedRouteFixture{issue: issue, handle: *action.RuntimeHandle, requestID: *action.RequestID}
}

func (w *driveWorld) seedTypedRoutes(t *testing.T) {
	t.Helper()
	fixture := seedTypedRouteFixture(t, w.rig, w.caller, driveProject)
	w.values["typedIssue"] = fixture.issue
	w.values["runtimeHandle"] = fixture.handle
	w.values["runtimeRequest"] = fixture.requestID
}

func (fixture typedRouteFixture) checkRead(t *testing.T, route string, got *httptest.ResponseRecorder) {
	t.Helper()
	switch route {
	case censusEngineEvents:
		page := decodeBody[engineevent.EngineEventsPage](t, got)
		project, found := legionProjectOf(fixture.issue), false
		for _, raw := range page.Events {
			var event engineevent.IssueStatusChangedEngine
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatalf("decode a typed engine event: %v", err)
			}
			if event.Project != project {
				t.Errorf("%s answered event %s of project %q, want only %q", route, event.EventID, event.Project, project)
			}
			if event.IssueKey == fixture.issue && event.Type == "issue.status_changed" && event.Payload.NewStatus == "todo" &&
				event.EventSeq > 0 && page.NextAfter >= event.EventSeq {
				found = true
			}
		}
		if found {
			return
		}
	case censusWorkRecord:
		record := decodeBody[engineevent.EngineWorkRecord](t, got)
		if record.IssueKey == fixture.issue && record.Custodian != nil && *record.Custodian == censusWorkArchitect &&
			slices.ContainsFunc(record.SessionRequests, func(request engineevent.EngineWorkSessionRequest) bool {
				return request.RequestID == fixture.requestID && request.RuntimeHandle != nil && *request.RuntimeHandle == fixture.handle
			}) {
			return
		}
	case censusRuntimeHandle:
		handle := decodeBody[engineevent.EngineRuntimeHandle](t, got)
		if handle.IssueKey == fixture.issue && handle.RuntimeHandle == fixture.handle && handle.RequestID == fixture.requestID &&
			handle.State == "open" && handle.Brief != nil && *handle.Brief == censusWorkBrief {
			return
		}
	default:
		return
	}
	t.Errorf("%s did not answer the seeded record for %s: %s", route, fixture.issue, cutBody(got.Body.String()))
}
