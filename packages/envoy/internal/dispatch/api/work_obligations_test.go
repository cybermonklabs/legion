package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

func (r workReportRig) fact(state, session string) map[string]any {
	return map[string]any{
		"request_id": uuid.NewString(), "run_epoch": 1, "mode_epoch": 1, "expected_revision": 1,
		"authority_epoch": nil, "request_id_of_session": r.sessionRequest, "session_attempt": r.attempt,
		"role": "implementer", "state": state, "session_id": session, "agent_key": "engine-implementer",
		"cause": state, "obligation": nil,
	}
}

func (r workReportRig) postFact(t *testing.T, who legionCredential, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return who.send(t, http.MethodPost, "/api/v2/issues/"+r.issueKey+"/session-facts", body)
}

func (r workReportRig) factCount(t *testing.T, want int) {
	t.Helper()
	var n int
	if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from issue_session_facts where issue_key = $1`, r.issueKey).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != want {
		t.Fatalf("session facts=%d, want %d", n, want)
	}
}

func TestARunningFactSetsTheAttemptAndTheArchitectSeesTheFact(t *testing.T) {
	r := newWorkReportRig(t)
	foreign := r.brokerCredential(t, "other project daemon", func(answer *ciphertoken.Introspection) {
		answer.Session = "legion-daemon:" + legionOtherProject
		answer.Scope = ciphertoken.ScopeLegionStatus
		answer.Projects = []string{legionOtherProject}
	})
	body := r.fact("running", reportWorkerSession)
	for _, withoutDaemon := range []legionCredential{foreign, r.worker} {
		if response := r.postFact(t, withoutDaemon, body); response.Code != http.StatusForbidden && response.Code != http.StatusNotFound {
			t.Fatalf("%s: HTTP %d: %s", withoutDaemon.name, response.Code, response.Body.String())
		}
	}
	spoof := r.credential(t, "the shared token naming the daemon's session")
	if response := r.postFact(t, spoof, body); response.Code != http.StatusBadRequest {
		t.Fatalf("caller-supplied actor must fail the wire contract: HTTP %d %s", response.Code, response.Body)
	}
	r.factCount(t, 0)
	r.storedRequestCount(t, body["request_id"], 0)
	daemon := r.credential(t, legionDaemonToken)
	requireWorkEngineStatus(t, r.postFact(t, daemon, body), http.StatusOK)
	r.factCount(t, 1)
	unscoped := r.provenSession(t, legionDaemonSessionOf(r.issueKey))
	requireWorkWriterRefused(t, r.postFact(t, unscoped, body))
	r.storedRequestCount(t, body["request_id"], 1)
	stored, err := readWorkRecordSessionFacts(t.Context(), r.database.Pool, r.issueKey)
	if err != nil || len(stored) != 1 || stored[0].SessionAttempt != r.attempt || stored[0].State != "running" {
		t.Fatalf("work record session facts: %+v, %v", stored, err)
	}
	var attempt, session, agent string
	if err := r.database.Pool.QueryRow(t.Context(), `
		select current_attempt::text, session_id, agent_key from work_session_requests where request_id = $1::text::uuid
	`, r.sessionRequest).Scan(&attempt, &session, &agent); err != nil {
		t.Fatal(err)
	}
	if attempt != r.attempt || session != reportWorkerSession || agent != "engine-implementer" {
		t.Fatalf("attempt identity=%q %q %q", attempt, session, agent)
	}
	var published engineevent.SessionFactRecordedArchitect
	if err := r.database.Pool.QueryRow(t.Context(), `
		select payload from events where issue_key = $1 and type = 'session.fact_recorded'
	`, r.issueKey).Scan(&published); err != nil {
		t.Fatal(err)
	}
	if published.Payload.SessionAttempt != r.attempt {
		t.Fatalf("architect fact does not name this attempt: %+v", published)
	}
}

func TestAReportAndItsObligationCommitTogetherWithNoArchitect(t *testing.T) {
	r := newWorkReportRig(t)
	daemon := r.credential(t, legionDaemonToken)
	requireWorkEngineStatus(t, r.postFact(t, daemon, r.fact("running", reportWorkerSession)), http.StatusOK)
	ctx := t.Context()
	var moved bool
	assertMovement := func(want bool) {
		t.Helper()
		if err := r.database.Pool.QueryRow(ctx, `
			select last_movement_at is not null from work_tasks where issue_key=$1 and task_id='implementation'`,
			r.issueKey).Scan(&moved); err != nil || moved != want {
			t.Fatalf("report moved the task=%t (%v), want %t", moved, err, want)
		}
	}
	assertMovement(false)
	if _, err := r.database.Pool.Exec(ctx, `alter table work_obligations add constraint reject_report_control check (kind <> 'report')`); err != nil {
		t.Fatal(err)
	}
	body := r.report()
	r.workEventCount(t, "work.report_recorded", 0)
	r.workEventCount(t, "work.obligation_opened", 0)
	requireWorkEngineStatus(t, r.postReport(t, r.worker, body), http.StatusInternalServerError)
	r.reportCounts(t, 0, 0, 0)
	r.storedRequestCount(t, body["request_id"], 0)
	r.workEventCount(t, "work.report_recorded", 0)
	r.workEventCount(t, "work.obligation_opened", 0)
	assertMovement(false)
	if _, err := r.database.Pool.Exec(ctx, `alter table work_obligations drop constraint reject_report_control`); err != nil {
		t.Fatal(err)
	}
	requireWorkEngineStatus(t, r.postReport(t, r.worker, body), http.StatusOK)
	r.reportCounts(t, 0, 1, 1)
	r.workEventCount(t, "work.report_recorded", 1)
	r.workEventCount(t, "work.obligation_opened", 1)
	assertMovement(true)
	reports, err := readWorkRecordReports(ctx, r.database.Pool, r.issueKey)
	if err != nil || len(reports) != 1 || reports[0].ObligationID == nil {
		t.Fatalf("work record reports: %+v, %v", reports, err)
	}
	obligations, err := readWorkRecordObligations(ctx, r.database.Pool, r.issueKey)
	if err != nil || len(obligations) != 1 || obligations[0].State != "open" ||
		obligations[0].ObligationID != *reports[0].ObligationID || obligations[0].SourceID != reports[0].ReportID {
		t.Fatalf("work record obligations: %+v, %v", obligations, err)
	}
	var opened engineevent.WorkObligationOpenedArchitect
	var opensBeforeReport, defaultDeadline bool
	if err := r.database.Pool.QueryRow(ctx, `
		select opened.payload, opened.seq < recorded.seq, o.deadline = o.owed_since + interval '15 minutes'
		from events opened
		join events recorded on recorded.issue_key=opened.issue_key and recorded.type='work.report_recorded'
		join work_obligations o on o.obligation_id::text=recorded.payload->'payload'->>'obligation_id'
		where opened.issue_key=$1 and opened.type='work.obligation_opened'
	`, r.issueKey).Scan(&opened, &opensBeforeReport, &defaultDeadline); err != nil {
		t.Fatal(err)
	}
	if opened.Payload.ObligationID != obligations[0].ObligationID ||
		opened.Payload.OwedSince != obligations[0].OwedSince || opened.Payload.Deadline != obligations[0].Deadline {
		t.Fatalf("obligation event differs from the record: %+v", opened.Payload)
	}
	if !opensBeforeReport || !defaultDeadline {
		t.Fatalf("report obligation opens before report event=%t, deadline 15 minutes after owed time=%t", opensBeforeReport, defaultDeadline)
	}
}

func (r workReportRig) workEventCount(t *testing.T, kind string, want int) {
	t.Helper()
	var got int
	if err := r.database.Pool.QueryRow(t.Context(), `
		select count(*) from events where issue_key = $1 and type = $2
	`, r.issueKey, kind).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("%s events: got %d, want %d", kind, got, want)
	}
}

func TestSessionStateObligationUsesTheProjectDaemonAndItsSource(t *testing.T) {
	r := newWorkReportRig(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	body := map[string]any{
		"request_id": uuid.NewString(), "run_epoch": 1, "mode_epoch": 1, "expected_revision": 1,
		"authority_epoch": nil, "kind": "session_state", "source_id": "attempt-1",
		"owed_since": now.Format(time.RFC3339Nano), "deadline": now.Add(time.Minute).Format(time.RFC3339Nano),
		"subject_issue": nil,
	}
	path := "/api/v2/issues/" + r.issueKey + "/obligations"
	requireWorkWriterRefused(t, r.worker.send(t, http.MethodPost, path, body))
	r.storedRequestCount(t, body["request_id"], 0)
	r.workEventCount(t, "work.obligation_opened", 0)
	daemon := r.credential(t, legionDaemonToken)
	post := func() engineevent.EngineRequestObligationResult {
		response := daemon.send(t, http.MethodPost, path, body)
		requireWorkEngineStatus(t, response, http.StatusOK)
		var answer engineevent.EngineHTTPAnswer
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		var result engineevent.EngineRequestObligationResult
		if err := json.Unmarshal(answer.Result, &result); err != nil {
			t.Fatal(err)
		}
		if answer.Answer != "committed" || result.AddressedIssue != r.issueKey || result.ObligationID == "" {
			t.Fatalf("obligation answer=%+v, result=%+v", answer, result)
		}
		return result
	}
	first := post()
	body["request_id"] = uuid.NewString()
	body["deadline"] = now.Add(2 * time.Minute).Format(time.RFC3339Nano)
	if repeat := post(); repeat != first {
		t.Fatalf("repeat obligation = %+v, want original %+v", repeat, first)
	}
	r.workEventCount(t, "work.obligation_opened", 1)
	obligations, err := readWorkRecordObligations(t.Context(), r.database.Pool, r.issueKey)
	if err != nil || len(obligations) != 1 || obligations[0].Kind != "session_state" ||
		obligations[0].ObligationID != first.ObligationID || obligations[0].SourceID != "attempt-1" ||
		obligations[0].Deadline != now.Add(time.Minute).Format(time.RFC3339Nano) {
		t.Fatalf("unexpected session-state obligations: %+v, %v", obligations, err)
	}
}
