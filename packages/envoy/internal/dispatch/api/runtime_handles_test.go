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
	const head = "1111111111111111111111111111111111111111"
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into work_reports
		(issue_key, report_id, task_id, session_request_id, session_attempt, state, payload)
		values ($1,$2,'implement',$3,$4,'credited',jsonb_build_object('report_id',$2::uuid,'outcome','changes','evidence',jsonb_build_object(
			'link','https://example.com/evidence','pull_requests',jsonb_build_array(jsonb_build_object('repo','example/project','number',7,'head',$5::text)))))`,
		key, reportID, id, uuid.NewString(), head); err != nil {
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
	if input.Outcome != "changes" || len(input.PullRequests) != 1 || input.PullRequests[0].Head != head ||
		input.PullRequests[0].Repo != "example/project" || input.PullRequests[0].Number != 7 {
		t.Fatalf("the runtime report input %s does not carry the report's outcome and its reviewed head %s", resolved.Inputs[0], head)
	}
	for _, name := range []string{"OUTSIDE", "worker"} {
		got := rig.serve(caller.presenting(t, http.MethodGet, path, name, nil))
		if got.Code == http.StatusOK {
			t.Fatalf("token %s extracted another runtime's handle: %s", name, got.Body)
		}
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update issues set run_epoch = 2 where key = $1`, key); err != nil {
		t.Fatal(err)
	}
	got = rig.serve(caller.presenting(t, http.MethodGet, path, "WORK", nil))
	if err := json.Unmarshal(got.Body.Bytes(), &resolved); got.Code != http.StatusOK || err != nil || resolved.State != "stale" {
		t.Fatalf("stale runtime handle: status=%d body=%s", got.Code, got.Body)
	}
}
