package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
)

const reportWorkerSession = "engine-report-worker"

type workReportRig struct {
	*legionStatusRig
	issueKey, sessionRequest, attempt string
	worker                            legionCredential
}

func newWorkReportRig(t *testing.T) workReportRig {
	t.Helper()
	rig := newLegionStatusRig(t)
	key := rig.issue(t, nil, "", "")
	request, attempt := uuid.NewString(), uuid.NewString()
	ctx := t.Context()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, stmt := range []string{
		`update issues set mode = 'a2', status = 'in_progress' where key = $1`,
		`insert into work_records (issue_key, record_revision) values ($1, 1)`,
		`insert into work_tasks (issue_key, task_id, state) values ($1, 'implementation', 'open')`,
	} {
		if _, err := tx.Exec(ctx, stmt, key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `
		insert into work_session_requests
		  (request_id, issue_key, task_id, role, state, run_epoch, mode_epoch, runtime_handle, brief, checkout, inputs)
		values ($2::text::uuid, $1, 'implementation', 'implementer', 'wanted', 1, 1, $2, '', '{}', '[]')
	`, key, request); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return workReportRig{rig, key, request, attempt, rig.provenSession(t, reportWorkerSession)}
}

func (r workReportRig) report() map[string]any {
	return map[string]any{
		"request_id": uuid.NewString(), "run_epoch": 1, "mode_epoch": 1, "expected_revision": 1,
		"authority_epoch": nil, "session_request_id": r.sessionRequest, "session_attempt": r.attempt,
		"outcome": "pass", "work_round": 1, "round_id": nil, "summary": "Implemented the task",
		"evidence": map[string]any{"start_commit": nil, "end_commit": nil, "link": nil, "pull_requests": []any{}},
		"attests":  []any{}, "failed_tasks": []any{}, "rating": nil,
	}
}

func (r workReportRig) postReport(t *testing.T, who legionCredential, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return who.send(t, http.MethodPost, "/api/v2/issues/"+r.issueKey+"/work-record/reports", body)
}

func requireWorkEngineStatus(t *testing.T, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("HTTP %d, want %d: %s", response.Code, status, response.Body.String())
	}
}

func requireWorkWriterRefused(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	requireWorkEngineStatus(t, response, http.StatusForbidden)
	var answer engineevent.EngineHTTPAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || answer.Answer != "refused" ||
		answer.Reason == nil || *answer.Reason != "writer_not_permitted" {
		t.Fatalf("expected a writer refusal, got %s", response.Body)
	}
}

func requireSameWorkAnswer(t *testing.T, first, retry *httptest.ResponseRecorder) {
	t.Helper()
	var a, b map[string]any
	if err := json.Unmarshal(first.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(retry.Body.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("replay changed answer: %s != %s", first.Body, retry.Body)
	}
}

func (r workReportRig) storedRequestCount(t *testing.T, request any, want int) {
	t.Helper()
	var got int
	if err := r.database.Pool.QueryRow(t.Context(), `
		select count(*) from engine_requests where issue_key = $1 and request_id = $2::text::uuid
	`, r.issueKey, request).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("stored answers for %s: got %d, want %d", request, got, want)
	}
}

func (r workReportRig) reportCounts(t *testing.T, awaiting, credited, obligations int) {
	t.Helper()
	var held, given, opened int
	if err := r.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from work_reports where issue_key = $1 and state = 'awaiting_receipt'),
		       (select count(*) from work_reports where issue_key = $1 and state = 'credited'),
		       (select count(*) from work_obligations where addressed_issue = $1 and kind = 'report')
	`, r.issueKey).Scan(&held, &given, &opened); err != nil {
		t.Fatal(err)
	}
	if held != awaiting || given != credited || opened != obligations {
		t.Fatalf("held=%d credited=%d report obligations=%d; want %d, %d, %d", held, given, opened, awaiting, credited, obligations)
	}
}

func TestA2ReportCreditsOnlyTheProvenWorkerAndReplaysTheFirstAnswer(t *testing.T) {
	r := newWorkReportRig(t)
	daemon := r.credential(t, legionDaemonToken)
	requireWorkEngineStatus(t, r.postFact(t, daemon, r.fact("running", reportWorkerSession)), http.StatusOK)
	other := r.provenSession(t, "engine-unassigned-worker")
	body := r.report()
	requireWorkWriterRefused(t, r.postReport(t, other, body))
	r.storedRequestCount(t, body["request_id"], 0)
	r.reportCounts(t, 0, 0, 0)
	first := r.postReport(t, r.worker, body)
	requireWorkEngineStatus(t, first, http.StatusOK)
	r.reportCounts(t, 0, 1, 1)
	requireWorkWriterRefused(t, r.postReport(t, other, body))
	r.storedRequestCount(t, body["request_id"], 1)
	retry := r.postReport(t, r.worker, body)
	requireWorkEngineStatus(t, retry, http.StatusOK)
	requireSameWorkAnswer(t, first, retry)
	body["request_id"] = uuid.NewString()
	requireWorkEngineStatus(t, r.postReport(t, r.worker, body), http.StatusOK)
	r.reportCounts(t, 0, 1, 1)
}

func TestA2EarlyReportWaitsForItsOwnRunningFact(t *testing.T) {
	r := newWorkReportRig(t)
	daemon := r.credential(t, legionDaemonToken)
	body := r.report()
	requireWorkWriterRefused(t, r.postReport(t, r.worker, body))
	r.storedRequestCount(t, body["request_id"], 0)
	requireWorkEngineStatus(t, r.postFact(t, daemon, r.fact("starting", reportWorkerSession)), http.StatusOK)
	requireWorkWriterRefused(t, r.postReport(t, r.provenSession(t, "engine-unassigned-worker"), body))
	r.storedRequestCount(t, body["request_id"], 0)
	r.reportCounts(t, 0, 0, 0)
	first := r.postReport(t, r.worker, body)
	requireWorkEngineStatus(t, first, http.StatusOK)
	r.reportCounts(t, 1, 0, 0)
	requireWorkEngineStatus(t, r.postFact(t, daemon, r.fact("running", "engine-unassigned-worker")), http.StatusOK)
	r.reportCounts(t, 1, 0, 0)
	running := r.fact("running", reportWorkerSession)
	ctx := t.Context()
	if _, err := r.database.Pool.Exec(ctx, `alter table work_obligations add constraint reject_running_credit_control check (kind <> 'report')`); err != nil {
		t.Fatal(err)
	}
	requireWorkEngineStatus(t, r.postFact(t, daemon, running), http.StatusInternalServerError)
	r.storedRequestCount(t, running["request_id"], 0)
	r.factCount(t, 2)
	r.reportCounts(t, 1, 0, 0)
	if _, err := r.database.Pool.Exec(ctx, `alter table work_obligations drop constraint reject_running_credit_control`); err != nil {
		t.Fatal(err)
	}
	requireWorkEngineStatus(t, r.postFact(t, daemon, running), http.StatusOK)
	r.reportCounts(t, 0, 1, 1)
	requireWorkEngineStatus(t, r.postFact(t, daemon, running), http.StatusOK)
	retry := r.postReport(t, r.worker, body)
	requireWorkEngineStatus(t, retry, http.StatusOK)
	requireSameWorkAnswer(t, first, retry)
	r.reportCounts(t, 0, 1, 1)
	var report engineevent.EngineWorkReport
	if err := r.database.Pool.QueryRow(t.Context(), `select payload from work_reports where issue_key = $1`, r.issueKey).Scan(&report); err != nil {
		t.Fatal(err)
	}
	if report.Author.Session != reportWorkerSession || report.Author.AgentKey != "engine-implementer" || report.ObligationID == nil {
		t.Fatalf("the credited report lost its author or obligation: %+v", report)
	}
}

func TestA2SupersededAttemptCannotAdvanceTheRequest(t *testing.T) {
	r := newWorkReportRig(t)
	daemon := r.credential(t, legionDaemonToken)
	requireWorkEngineStatus(t, r.postFact(t, daemon, r.fact("running", reportWorkerSession)), http.StatusOK)
	firstAttempt := r.attempt
	late := r.report()
	r.attempt = uuid.NewString()
	secondSession := "engine-next-worker"
	requireWorkEngineStatus(t, r.postFact(t, daemon, r.fact("running", secondSession)), http.StatusOK)
	r.attempt = firstAttempt
	requireWorkEngineStatus(t, r.postFact(t, daemon, r.fact("running", reportWorkerSession)), http.StatusOK)
	response := r.postReport(t, r.worker, late)
	requireWorkEngineStatus(t, response, http.StatusOK)
	answer := decodeBody[engineevent.EngineHTTPAnswer](t, response)
	var result engineevent.EngineRequestReportResult
	if err := json.Unmarshal(answer.Result, &result); err != nil || !result.Late || result.ObligationID != nil {
		t.Fatalf("superseded attempt was not recorded only as history: %s", response.Body)
	}
	r.reportCounts(t, 0, 0, 0)
	if err := r.database.Pool.QueryRow(t.Context(), `
		select current_attempt::text from work_session_requests where request_id = $1::text::uuid
	`, r.sessionRequest).Scan(&r.attempt); err != nil {
		t.Fatal(err)
	}
	if r.attempt == firstAttempt {
		t.Fatal("duplicate running fact made the superseded attempt current again")
	}
	requireWorkEngineStatus(t, r.postReport(t, r.provenSession(t, secondSession), r.report()), http.StatusOK)
	r.reportCounts(t, 0, 1, 1)
}

func TestA2CurrentAttemptMayReportWithItsOriginalModeEpoch(t *testing.T) {
	r := newWorkReportRig(t)
	daemon := r.credential(t, legionDaemonToken)
	requireWorkEngineStatus(t, r.postFact(t, daemon, r.fact("running", reportWorkerSession)), http.StatusOK)
	body := r.report()
	if _, err := r.database.Pool.Exec(t.Context(), `
		with moved as (update issues set mode_epoch = 2 where key = $1)
		update work_session_requests set mode_epoch = 2 where issue_key = $1
	`, r.issueKey); err != nil {
		t.Fatal(err)
	}
	first := r.postReport(t, r.worker, body)
	requireWorkEngineStatus(t, first, http.StatusOK)
	r.reportCounts(t, 0, 1, 1)
	requireWorkWriterRefused(t, r.postReport(t, r.provenSession(t, "engine-unassigned-worker"), body))
	retry := r.postReport(t, r.worker, body)
	requireWorkEngineStatus(t, retry, http.StatusOK)
	requireSameWorkAnswer(t, first, retry)
	r.reportCounts(t, 0, 1, 1)
}

func TestASubOwnerReportsToItsParentOnlyWhileHoldingChildCustody(t *testing.T) {
	t.Parallel()
	rig, caller, parent, revision := newWorkLedgerRig(t)
	child := createChildIssue(t, rig.handler, "WORK", parent, "Canonical child").Key
	for _, session := range []string{"former-child-owner", "child-owner"} {
		token := liveNamedToken(caller.jkt)
		token.Session, token.Projects = session, []string{"WORK"}
		rig.broker.Says(session, token)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update issues set mode = 'a2', parent_key = $2, claimed_by = '{"kind":"session","id":"child-owner"}', claimed_at = now()
		where key = $1
	`, child, parent); err != nil {
		t.Fatal(err)
	}
	decision := workLedgerBody(revision)
	decision["actions"] = []any{engineevent.EnginePlanSelectAction{
		ActionID: uuid.NewString(), Kind: "plan_select", PlanRevision: 1, Source: "architect",
		Tasks: []engineevent.EnginePlanSelectionTask{{TaskID: "subsystem", SubOwner: &engineevent.EnginePlanSubOwner{ChildIssue: child},
			Needs: []engineevent.EnginePlanNeed{}, Steps: []engineevent.EnginePlanSelectionStep{}, PullRequests: []engineevent.EngineEventPullRequest{}}},
		Roles: []engineevent.EnginePlanRole{}, Dispositions: []engineevent.EnginePlanDisposition{},
	}}
	base := "/api/v2/issues/"
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPost, base+parent+"/work-record/decisions", "architect", decision)), http.StatusOK)
	childRead := rig.serve(caller.presenting(t, http.MethodGet, base+child+"/work-record", "child-owner", nil))
	requireWorkEngineStatus(t, childRead, http.StatusOK)
	record := decodeBody[engineevent.EngineWorkRecord](t, childRead)
	if len(record.SubOwnerOf) != 1 || record.SubOwnerOf[0].ParentIssue != parent || record.SubOwnerOf[0].TaskID != "subsystem" {
		t.Fatalf("child did not receive its parent request: %s", childRead.Body)
	}
	request := record.SubOwnerOf[0].RequestID
	report := engineevent.EngineWorkReportRequest{
		RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision, AuthorityEpoch: new(int64(1)),
		SessionRequestID: request, WorkRound: 1, Outcome: "fail", Summary: "Join failed",
		Evidence: engineevent.EngineReportEvidence{PullRequests: []engineevent.EnginePullRequestHead{}},
		Attests:  []string{}, FailedTasks: []string{},
	}
	post := func(token string) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodPost, base+parent+"/work-record/reports", token, report))
	}
	requireWorkWriterRefused(t, post("former-child-owner"))
	requireWorkWriterRefused(t, post("worker"))
	first := post("child-owner")
	requireWorkEngineStatus(t, first, http.StatusOK)
	requireWorkWriterRefused(t, post("former-child-owner"))
	requireSameWorkAnswer(t, first, post("child-owner"))
	stillOpen := rig.serve(caller.presenting(t, http.MethodGet, base+child+"/work-record", "child-owner", nil))
	requireWorkEngineStatus(t, stillOpen, http.StatusOK)
	if got := decodeBody[engineevent.EngineWorkRecord](t, stillOpen); len(got.SubOwnerOf) != 1 || got.SubOwnerOf[0].RequestID != request {
		t.Fatalf("failed join hid the open request: %s", stillOpen.Body)
	}
	report.RequestID, report.Outcome, report.Summary = uuid.NewString(), "pass", "Joined and passed"
	passed := post("child-owner")
	requireWorkEngineStatus(t, passed, http.StatusOK)
	if _, err := rig.database.Pool.Exec(t.Context(), `update issues set claimed_by = '{"kind":"session","id":"former-child-owner"}', claimed_at = now() where key = $1`, child); err != nil {
		t.Fatal(err)
	}
	requireSameWorkAnswer(t, passed, post("child-owner"))
	report.RequestID = uuid.NewString()
	requireWorkWriterRefused(t, post("child-owner"))
	requireWorkEngineStatus(t, post("former-child-owner"), http.StatusOK)
	parentRead := rig.serve(caller.presenting(t, http.MethodGet, base+parent+"/work-record", "architect", nil))
	requireWorkEngineStatus(t, parentRead, http.StatusOK)
	parentRecord := decodeBody[engineevent.EngineWorkRecord](t, parentRead)
	if len(parentRecord.Reports) != 3 || parentRecord.Reports[0].Outcome != "fail" ||
		parentRecord.Reports[1].Outcome != "pass" || !parentRecord.Reports[2].Late {
		t.Fatalf("parent did not credit the child's failure then pass: %s", parentRead.Body)
	}
	for _, got := range parentRecord.Reports[:2] {
		if got.RequestID != request || got.Author.Session != "child-owner" || got.SessionAttempt != nil {
			t.Fatalf("parent changed the source of the child's report: %+v", got)
		}
	}
}
