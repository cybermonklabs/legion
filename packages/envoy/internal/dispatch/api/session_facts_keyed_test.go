package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
)

func TestLostKeyedSessionUsesTheNewestReservationAndNamesOriginalWork(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	path := "/api/v2/issues/" + key
	decision := workLedgerBody(revision)
	decision["actions"] = []engineevent.EngineSessionRequestAction{{ActionID: uuid.NewString(), Kind: "session_request", TaskID: "original-task",
		Role: "implementer", AgentKey: new("original-key"), Brief: "private task instructions", Inputs: []string{}, Checkout: engineevent.EngineCheckout{Repo: "example/project", Ref: "main"}}}
	asked := rig.serve(caller.presenting(t, http.MethodPost, path+"/work-record/decisions", "architect", decision))
	requireWorkEngineStatus(t, asked, http.StatusOK)
	answer := decodeBody[engineevent.EngineHTTPAnswer](t, asked)
	var result engineevent.EngineRequestWorkDecisionResult
	if err := json.Unmarshal(answer.Result, &result); err != nil || len(result.Actions) != 1 || result.Actions[0].RequestID == nil {
		t.Fatalf("missing original request: %s", asked.Body)
	}
	rig.broker.Says("daemon", liveDaemonTokenOf(caller.jkt, "WORK"))
	attempt := uuid.NewString()
	writeFact := func(state, cause, session string) {
		t.Helper()
		fact := engineevent.EngineSessionFactRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
			RequestIDOfSession: result.Actions[0].RequestID, SessionAttempt: attempt, Role: "implementer", State: state, Cause: cause, SessionID: &session}
		if state == "running" {
			fact.AgentKey = new("original-key")
		}
		requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPost, path+"/session-facts", "daemon", fact)), http.StatusOK)
	}
	writeFact("starting", "starting", "old-session")
	writeFact("starting", "keyed_session_lost", "replacement-session")
	replacement := liveNamedToken(caller.jkt)
	replacement.Session, replacement.Projects = "replacement-session", []string{"WORK"}
	rig.broker.Says("replacement", replacement)
	early := engineevent.EngineWorkReportRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
		SessionRequestID: *result.Actions[0].RequestID, SessionAttempt: &attempt, WorkRound: 1, Outcome: "pass", Summary: "Replacement work",
		Attests: []string{}, FailedTasks: []string{}, Evidence: engineevent.EngineReportEvidence{PullRequests: []engineevent.EnginePullRequestHead{}}}
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPost, path+"/work-record/reports", "replacement", early)), http.StatusOK)
	writeFact("running", "running", "old-session")
	writeFact("running", "running", "replacement-session")
	var bound *string
	if err := rig.database.Pool.QueryRow(t.Context(), `select session_id from work_session_requests where request_id=$1`, *result.Actions[0].RequestID).Scan(&bound); err != nil || bound == nil || *bound != "replacement-session" {
		t.Errorf("attempt did not bind the newest reservation: %v (%v)", bound, err)
	}
	var reportState string
	if err := rig.database.Pool.QueryRow(t.Context(), `select state from work_reports where issue_key=$1 and report_id=$2`, key, early.RequestID).Scan(&reportState); err != nil || reportState != "credited" {
		t.Errorf("replacement's early report was not credited by its receipt: %q (%v)", reportState, err)
	}
	var payload json.RawMessage
	var noEngine bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select payload->'payload',engine_payload is null from events
		where issue_key=$1 and type='session.fact_recorded' and payload->'payload'->>'cause'='keyed_session_lost'`, key).Scan(&payload, &noEngine); err != nil {
		t.Fatal(err)
	}
	var named map[string]any
	if err := json.Unmarshal(payload, &named); err != nil || named["task_id"] != "original-task" || named["agent_key"] != "original-key" || named["brief"] != nil || !noEngine {
		t.Errorf("lost-key fact must name the stored task and agent only for the architect: %s, architect only=%t (%v)", payload, noEngine, err)
	}
	var projected bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(
		engine_payload->'payload'=jsonb_build_object('request_id',$2::text,'state','running'),false)
		from events where issue_key=$1 and type='session.fact_recorded' and payload->'payload'->>'state'='running'
		order by id desc limit 1`, key, *result.Actions[0].RequestID).Scan(&projected); err != nil || !projected {
		t.Errorf("the replacement's running receipt must project only the request and state: %t (%v)", projected, err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update work_session_requests set state='cancelled' where request_id=$1`, *result.Actions[0].RequestID); err != nil {
		t.Fatal(err)
	}
	writeFact("starting", "keyed_session_lost", "after-stop")
	var persisted int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from issue_session_facts where issue_key=$1
		and payload->>'session_id'='after-stop'`, key).Scan(&persisted); err != nil || persisted != 1 {
		t.Fatalf("cancelled request lost its session fact: %d (%v)", persisted, err)
	}
}
