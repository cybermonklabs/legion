package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
)

func TestRuntimeHandleReadsCurrentReportsAndKeepsCheckout(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	body := workLedgerBody(revision)
	body["actions"] = []any{map[string]any{
		"action_id": uuid.NewString(), "kind": "session_request", "task_id": "implement",
		"role": "implementer", "model": nil, "work_label": "Implement", "agent_key": nil,
		"brief": "Use the provided checkout", "inputs": []string{},
		"checkout": map[string]any{"repo": "example/project", "ref": "main", "commit": nil, "base": nil, "copy_key": "shared", "pod_key": "separate"},
	}}
	created := rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+key+"/work-record/decisions", "architect", body))
	var answer engineevent.EngineHTTPAnswer
	var result engineevent.EngineRequestWorkDecisionResult
	if err := json.Unmarshal(created.Body.Bytes(), &answer); created.Code != http.StatusOK || err != nil ||
		json.Unmarshal(answer.Result, &result) != nil || len(result.Actions) != 1 || result.Actions[0].RequestID == nil || result.Actions[0].RuntimeHandle == nil {
		t.Fatalf("create runtime handle: status=%d body=%s", created.Code, created.Body)
	}
	id, handle, reportID := *result.Actions[0].RequestID, *result.Actions[0].RuntimeHandle, uuid.NewString()
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into work_reports
		(issue_key, report_id, task_id, session_request_id, session_attempt, state, payload)
		values ($1,$2,'implement',$3,$4,'credited',jsonb_build_object('report_id',$2::uuid,'evidence',jsonb_build_object('link','https://example.com/evidence')))`, key, reportID, id, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	for _, project := range []string{"WORK", "OUTSIDE"} {
		token := liveNamedToken(caller.jkt)
		token.Session, token.Scope, token.Projects = "legion-runtime:"+project, "legion-runtime", []string{project}
		rig.broker.Says(project, token)
	}
	path := "/api/v2/runtime-handles/" + handle
	got := rig.serve(caller.presenting(t, http.MethodGet, path, "WORK", nil))
	var resolved engineevent.EngineRuntimeHandle
	if err := json.Unmarshal(got.Body.Bytes(), &resolved); got.Code != http.StatusOK || err != nil || resolved.Brief == nil || *resolved.Brief != "Use the provided checkout" || resolved.Checkout == nil || resolved.Checkout.CopyKey == nil || *resolved.Checkout.CopyKey != "shared" || resolved.Checkout.PodKey == nil || *resolved.Checkout.PodKey != "separate" || len(resolved.Inputs) != 1 {
		t.Fatalf("runtime handle: status=%d body=%s", got.Code, got.Body)
	}
	var input engineevent.EngineRuntimeReportInput
	if err := json.Unmarshal(resolved.Inputs[0], &input); err != nil || input.ReportID != reportID || input.EvidenceLink == nil {
		t.Fatalf("runtime report input: %s", resolved.Inputs[0])
	}
	for _, name := range []string{"OUTSIDE", "worker"} {
		got := rig.serve(caller.presenting(t, http.MethodGet, path, name, nil))
		if got.Code == http.StatusOK {
			t.Fatalf("token %s extracted another runtime's handle: %s", name, got.Body)
		}
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update issue_engine_state set run_epoch = 2 where issue_key = $1`, key); err != nil {
		t.Fatal(err)
	}
	got = rig.serve(caller.presenting(t, http.MethodGet, path, "WORK", nil))
	if err := json.Unmarshal(got.Body.Bytes(), &resolved); got.Code != http.StatusOK || err != nil || resolved.State != "stale" {
		t.Fatalf("stale runtime handle: status=%d body=%s", got.Code, got.Body)
	}
}

func TestRuntimeHandleReadFailsWithoutWorkReportsTable(t *testing.T) {
	t.Parallel()
	rig, caller, key, _ := newWorkLedgerRig(t)
	handle := uuid.NewString()
	seedExec(t, rig.database, "open runtime handle", `insert into work_session_requests
		(request_id, issue_key, task_id, role, runtime_handle)
		values ($1::text::uuid, $2, 'implement', 'implementer', $3)`, uuid.NewString(), key, handle)
	token := liveNamedToken(caller.jkt)
	token.Session, token.Scope, token.Projects = "legion-runtime:WORK", "legion-runtime", []string{"WORK"}
	rig.broker.Says("WORK", token)
	path := "/api/v2/runtime-handles/" + handle

	empty := rig.serve(caller.presenting(t, http.MethodGet, path, "WORK", nil))
	requireTaken(t, "open handle without reports", empty, http.StatusOK)
	if got := decodeBody[engineevent.EngineRuntimeHandle](t, empty); got.State != "open" || got.Inputs == nil || len(got.Inputs) != 0 {
		t.Fatalf("open handle without reports: %s", empty.Body)
	}

	seedExec(t, rig.database, "make reports unavailable", `alter table work_reports rename to unavailable_work_reports`)
	missing := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/runtime-handles/"+uuid.NewString(), "WORK", nil))
	requireTaken(t, "unknown runtime handle", missing, http.StatusNotFound)
	unavailable := rig.serve(caller.presenting(t, http.MethodGet, path, "WORK", nil))
	requireTaken(t, "open handle with a missing reports table", unavailable, http.StatusInternalServerError)
}

func TestWorkRecordReadFailsWithoutRequiredTables(t *testing.T) {
	t.Parallel()
	rig, caller, key, _ := newWorkLedgerRig(t)
	path := "/api/v2/issues/" + key + "/work-record"

	empty := rig.serve(caller.presenting(t, http.MethodGet, path, "architect", nil))
	requireTaken(t, "issue without recorded work", empty, http.StatusOK)
	if got := decodeBody[engineevent.EngineWorkRecord](t, empty); got.RecordRevision != 0 || got.DeliverySet != nil || got.Reports == nil || len(got.Reports) != 0 {
		t.Fatalf("issue without recorded work: %s", empty.Body)
	}

	for _, table := range []string{"work_reports", "work_obligations", "issue_session_facts", "work_pr_finalized"} {
		t.Run(table, func(t *testing.T) {
			seedExec(t, rig.database, "make "+table+" unavailable", `alter table `+table+` rename to unavailable_work_record_table`)
			unavailable := rig.serve(caller.presenting(t, http.MethodGet, path, "architect", nil))
			seedExec(t, rig.database, "restore "+table, `alter table unavailable_work_record_table rename to `+table)
			requireTaken(t, "work record with a missing "+table+" table", unavailable, http.StatusInternalServerError)
		})
	}
}
