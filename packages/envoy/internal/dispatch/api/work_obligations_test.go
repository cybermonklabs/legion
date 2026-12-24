package api

import (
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
	var emitted bool
	if err := r.database.Pool.QueryRow(t.Context(), `select coalesce(
		engine_payload->'payload'=jsonb_build_object('request_id',$2::text,'state','running'),false)
		from events where issue_key=$1 and type='session.fact_recorded'`,
		r.issueKey, r.sessionRequest).Scan(&emitted); err != nil || !emitted {
		t.Fatalf("engine event must carry only the running request and state: %t (%v)", emitted, err)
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
	if err := r.database.Pool.QueryRow(ctx, `
		select payload from events where issue_key = $1 and type = 'work.obligation_opened'
	`, r.issueKey).Scan(&opened); err != nil {
		t.Fatal(err)
	}
	if opened.Payload.ObligationID != obligations[0].ObligationID ||
		opened.Payload.OwedSince != obligations[0].OwedSince || opened.Payload.Deadline != obligations[0].Deadline {
		t.Fatalf("obligation event differs from the record: %+v", opened.Payload)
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
	requireWorkEngineStatus(t, daemon.send(t, http.MethodPost, path, body), http.StatusOK)
	body["request_id"] = uuid.NewString()
	requireWorkEngineStatus(t, daemon.send(t, http.MethodPost, path, body), http.StatusOK)
	r.workEventCount(t, "work.obligation_opened", 1)
	obligations, err := readWorkRecordObligations(t.Context(), r.database.Pool, r.issueKey)
	if err != nil || len(obligations) != 1 || obligations[0].Kind != "session_state" ||
		obligations[0].SourceID != "attempt-1" || obligations[0].Deadline != body["deadline"] {
		t.Fatalf("unexpected session-state obligations: %+v, %v", obligations, err)
	}
}

func TestAnOrdinaryCheckFailureOpensAnObligationOnlyAtTheCurrentHead(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	rig.exec(t, `update issues set mode='a2',status='in_progress' where key=$1`, rig.issue)
	rig.exec(t, `insert into work_tasks(issue_key,task_id) values($1,'build')`, rig.issue)
	rig.exec(t, `insert into work_pr_bindings(repo,number,issue_key,task_id,carrier_issue) values($1,70,$2,'build',$2)`, ciJobRepository, rig.issue)
	pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, time.Now())
	computed := checkStatesComputed{artifact: &rig.verification, heads: []headStates{{repo: ciJobRepository, head: eachHeadH1,
		checks: []string{"k1", "k2"}, states: []checkStateAt{
			{check: "k1", version: 1, state: "yes"},
			{check: "k2", version: 1, state: "no", reason: "fail"},
		}}}}
	settle := func() {
		t.Helper()
		computed.engineHooks, computed.afterCommit = nil, nil
		if err := rig.settler.prepareEngineCheckStateHooks(t.Context(), rig.issue, &computed); err != nil {
			t.Fatal(err)
		}
		if _, err := rig.settler.publish(t.Context(), rig.issue, nil, 0, computed); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		settle()
	}
	pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, time.Now())
	computed.heads[0].states[0].state, computed.heads[0].states[0].reason = "no", "fail"
	settle()
	var count int
	var source *string
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*),min(source_id) from work_obligations where addressed_issue=$1 and kind='check_state'`,
		rig.issue).Scan(&count, &source); err != nil || count != 1 || source == nil || *source != ciJobRepository+":"+eachHeadH1+":k2:1" {
		t.Fatalf("an ordinary failed check should open one obligation, not the passing check or its retry: %d %v (%v)", count, source, err)
	}
}

func TestAnAnswerAndItsObligationCommitWithoutStartingTheIssue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ mode, status string }{{"a1", "in_progress"}, {"a2", "in_progress"}, {"a2", "backlog"}} {
		t.Run(row.mode+"/"+row.status, func(t *testing.T) {
			status := row.status
			handler, database := newTestHandlerWithStore(t)
			key := createTestIssue(t, handler, "WORK", "Answer with no architect")
			ask := createChangeableAsk(t, handler, key)
			ctx := t.Context()
			if _, err := database.Pool.Exec(ctx, `update issues set mode = $3, status = $2 where key = $1`, key, status, row.mode); err != nil {
				t.Fatal(err)
			}
			answer := func() *httptest.ResponseRecorder {
				return dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
					"selected": []string{"Ship"}, "expected_edited_at": ask.EditedAt,
				}, "alice")
			}
			if _, err := database.Pool.Exec(ctx, `alter table work_obligations add constraint reject_ask_credit_control check (kind <> 'ask_answer')`); err != nil {
				t.Fatal(err)
			}
			edge := eventHead(t, database)
			requireWorkEngineStatus(t, answer(), http.StatusInternalServerError)
			requireAskState(t, database, "the answer whose obligation could not commit", ask.ID, "open")
			if _, err := database.Pool.Exec(ctx, `alter table work_obligations drop constraint reject_ask_credit_control`); err != nil {
				t.Fatal(err)
			}
			requireWorkEngineStatus(t, answer(), http.StatusOK)
			requireAskState(t, database, "the answer with its obligation", ask.ID, "answered")
			var gotStatus string
			var id, eventID string
			var statusEvents int
			if err := database.Pool.QueryRow(ctx, `
				select i.status, o.obligation_id::text, e.payload->>'obligation_id',
				       (select count(*) from events where issue_key = i.key and type = 'issue.status_changed' and id > $3)
				from issues i
				join events e on e.issue_key = i.key and e.type = 'ask.answered' and e.payload->>'id' = $2
				join work_obligations o on o.addressed_issue = i.key and o.kind = 'ask_answer' and o.obligation_id::text = e.payload->>'obligation_id'
				where i.key = $1
			`, key, ask.ID, edge).Scan(&gotStatus, &id, &eventID, &statusEvents); err != nil {
				t.Fatal(err)
			}
			if gotStatus != status || id != eventID || statusEvents != 0 {
				t.Fatalf("status=%s, obligation=%s (answer: %s), status events=%d", gotStatus, id, eventID, statusEvents)
			}
		})
	}
}

func TestAChangedAnswerReopensWorkAfterTheFirstAnswerWasDecided(t *testing.T) {
	t.Parallel()
	handler, db := newTestHandlerWithStore(t)
	issue := createTestIssue(t, handler, "WORK", " A new decision from the reader")
	ask := createChangeableAsk(t, handler, issue)
	if _, err := db.Pool.Exec(t.Context(), `update issues set mode='a2' where key=$1`, issue); err != nil {
		t.Fatal(err)
	}
	first := answerAskForChange(t, handler, ask.ID, "alice", "Ship", nil)
	if _, err := db.Pool.Exec(t.Context(), `update work_obligations set state='decided' where addressed_issue=$1 and kind='ask_answer'`, issue); err != nil {
		t.Fatal(err)
	}
	firstAt := timestampValue(first.Answer.At)
	answerAskForChange(t, handler, ask.ID, "alice", "Hold", &firstAt)
	var open, decided, names int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) filter (where state='open'),count(*) filter (where state='decided'),
		count(*) filter (where source_id ~ '^[A-Za-z0-9][A-Za-z0-9_.:/#-]*$' and split_part(source_id,'#',1)=$2 and split_part(source_id,'#',2)<>'')
		from work_obligations where addressed_issue=$1 and kind='ask_answer'`, issue, ask.ID).Scan(&open, &decided, &names); err != nil || open != 1 || decided != 1 || names != 2 {
		t.Fatalf("changed answer produced %d open and %d decided obligations (%v)", open, decided, err)
	}
}
