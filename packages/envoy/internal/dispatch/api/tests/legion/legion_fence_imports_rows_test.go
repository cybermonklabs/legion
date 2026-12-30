//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

func fenceImportRows(t *testing.T) (*fenceRig, *filestest.Memory, []fenceRouteWrite) {
	t.Helper()
	rig, memory := newFenceRowsRig(t, testserver.TestServerOptions{})
	issue := rig.issues[fenceTestProject]
	const builder, tester, agent = "session-0123456789abcdef", "session-fedcba9876543210", "legion-fencea-1-tester"
	importPath := "/api/v2/issues/" + issue + "/workflow/import"
	importID, planID, team, build := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	var testTask string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select 'converted-' || md5(jsonb_build_array($1::text, 1, 'default', 2)::text)`, issue).Scan(&testTask); err != nil {
		t.Fatalf("derive the converted tester task's id: %v", err)
	}
	place := map[string]any{"workspace": "issue", "place_key": "legion/" + issue, "revision": apitest.TaskWorkflowHead}
	imported := map[string]any{
		"import_id": importID, "team_run": team,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
			{"id": "default", "role": "implementer", "type": "implementation", "needs": []string{}, "merges": false},
			{"id": testTask, "role": "tester", "type": "testing", "needs": []string{"default"}, "attests": []string{"default"}, "workspace": "issue", "merges": false},
		}},
		"attempts": []map[string]any{{
			"id": build, "task": "default", "team_run": team, "current": true, "started_at": apitest.StepStart, "decision": "pass",
			"role": "implementer", "type": "implementation", "legacy_task": "default", "legacy_place": 1,
			"launches": []map[string]any{{"number": 1, "session": builder, "binding_id": uuid.NewString(), "agent_key": "legion-fencea-1-implementer", "placement": place}},
			"report": map[string]any{"id": uuid.NewString(), "issue": issue, "run": build, "launch": 1, "session": builder,
				"status": "applied", "summary": "Built", "body": "", "commit": apitest.TaskWorkflowHead},
		}},
	}
	run := uuid.NewSHA1(uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record")), []byte(issue+"/1/default/step/2/1"))
	continued := map[string]any{"import_id": importID, "plan_id": planID, "generation": 1, "start": 1, "attempt": map[string]any{
		"id": run.String(), "task": testTask, "team_run": team, "current": true, "started_at": apitest.StepStart,
		"role": "tester", "type": "testing", "legacy_task": "default", "legacy_place": 2,
		"inputs": []map[string]any{{"attempt": build, "attests": true}},
		"launches": []map[string]any{{"number": 1, "session": tester, "binding_id": uuid.NewSHA1(run, []byte("launch/1")).String(),
			"agent_key": agent, "placement": place}},
	}}
	send := func(path string, body map[string]any) func(t *testing.T) *http.Request {
		return func(t *testing.T) *http.Request { return rig.daemonWrite(t, http.MethodPut, path, 2, body) }
	}
	return rig, memory, []fenceRouteWrite{
		{route: "PUT /api/v2/issues/{key}/workflow/import", key: "a-deposed-daemons-task-import", before: func(t *testing.T) {
			imported["person_wait"] = map[string]any{"id": uuid.NewString(), "ask_revision": 1,
				"ask_id": apitest.CreateSessionAsk(t, rig.Handler, issue, "Which version ships?")}
		}, request: send(importPath, imported), admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			for _, query := range []string{
				`select count(*) from workflow_task_imports where issue_key = $1`,
				`select count(*) from workflow_run_reports where issue_key = $1`,
			} {
				if rows := apitest.CountRows(t, rig.Database, query, issue); rows != 1 {
					t.Errorf("the admitted import stored %d rows for %s, want one: %s", rows, query, response.Body.String())
				}
			}
		}},
		{route: "PUT /api/v2/issues/{key}/workflow/import/continuation", key: "a-deposed-daemons-task-continuation", before: func(t *testing.T) {
			apitest.WantStatus(t, "the step the daemon records for its tester", rig.Serve(rig.daemonWrite(t, http.MethodPut,
				"/api/v1/issues/"+issue+"/steps/"+run.String(), 2, apitest.WithFields(apitest.ImplementerStart(apitest.DaemonSessionOf(fenceTestProject)),
					map[string]any{"role": "tester", "type": "testing", "agent": agent}))), http.StatusOK)
		}, request: send(importPath+"/continuation", continued), admitted: func(t *testing.T, response *httptest.ResponseRecorder) {
			if rows := apitest.CountRows(t, rig.Database, `select count(*) from workflow_task_import_continuations where issue_key = $1 and run_id = $2`, issue, run.String()); rows != 1 {
				t.Errorf("the admitted continuation stored %d receipts, want one: %s", rows, response.Body.String())
			}
		}},
	}
}
