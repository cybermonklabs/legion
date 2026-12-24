package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestWorkRecordDeliveryBindingsAndTaskTerminal(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	if _, err := rig.database.Pool.Exec(t.Context(), `update projects set default_repo='example/project' where key='WORK'`); err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/issues/" + key + "/work-record"
	body := func(second int) map[string]any {
		return map[string]any{
			"request_id": uuid.NewString(), "run_epoch": 1, "mode_epoch": 1, "expected_revision": revision,
			"authority_epoch": 1, "expected_record_revision": 0, "verification_version": 1, "delivers": "repository",
			"pull_requests": []any{
				map[string]any{"repo": "example/project", "number": 1, "task_id": "first", "carrier_issue": key},
				map[string]any{"repo": "example/project", "number": second, "task_id": "second", "carrier_issue": key},
			},
		}
	}
	got := rig.serve(caller.presenting(t, http.MethodPut, path+"/delivery-set", "architect", body(1)))
	var answer engineevent.EngineHTTPAnswer
	if err := json.Unmarshal(got.Body.Bytes(), &answer); err != nil || answer.Reason == nil || *answer.Reason != "plan_cannot_run" {
		t.Fatalf("duplicate binding: status=%d body=%s", got.Code, got.Body)
	}
	got = rig.serve(caller.presenting(t, http.MethodPut, path+"/delivery-set", "architect", body(2)))
	if err := json.Unmarshal(got.Body.Bytes(), &answer); got.Code != http.StatusOK || err != nil || answer.Answer != "committed" {
		t.Fatalf("two bindings: status=%d body=%s", got.Code, got.Body)
	}
	done := workLedgerBody(revision)
	done["expected_record_revision"] = 1
	done["actions"] = []any{map[string]any{"action_id": uuid.NewString(), "kind": "task_terminal", "task_id": "first", "outcome": "done", "reason": "Finished"}}
	got = rig.serve(caller.presenting(t, http.MethodPost, path+"/decisions", "architect", done))
	if err := json.Unmarshal(got.Body.Bytes(), &answer); got.Code != http.StatusOK || err != nil || answer.Answer != "committed" {
		t.Fatalf("task terminal: status=%d body=%s", got.Code, got.Body)
	}
	got = rig.serve(caller.presenting(t, http.MethodGet, path, "architect", nil))
	var record engineevent.EngineWorkRecord
	if err := json.Unmarshal(got.Body.Bytes(), &record); got.Code != http.StatusOK || err != nil || len(record.Tasks) != 2 || record.Tasks[0].TaskID != "first" || record.Tasks[0].State != "done" || len(record.Tasks[0].PullRequests) != 1 || record.Tasks[0].LastMovementAt == nil {
		t.Fatalf("work record: status=%d body=%s", got.Code, got.Body)
	}
	var facts int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = 'work.task_terminal'`, key).Scan(&facts); err != nil || facts != 1 {
		t.Fatalf("terminal event count=%d error=%v, want one", facts, err)
	}
}

func TestRuntimeCanReadItsProjectWorkRecordButDaemonAndForeignRuntimeCannot(t *testing.T) {
	t.Parallel()
	rig, caller, key, _ := newWorkLedgerRig(t)
	rig.broker.Says("daemon", liveDaemonTokenOf(caller.jkt, "WORK"))
	for _, project := range []string{"WORK", "OUTSIDE"} {
		token := liveNamedToken(caller.jkt)
		token.Session, token.Scope, token.Projects = "legion-runtime:"+project, "legion-runtime", []string{project}
		rig.broker.Says(project, token)
	}
	for _, row := range []struct {
		token   string
		allowed bool
	}{{"WORK", true}, {"OUTSIDE", false}, {"daemon", false}, {"worker", false}} {
		got := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/issues/"+key+"/work-record", row.token, nil))
		if (got.Code == http.StatusOK) != row.allowed {
			t.Errorf("token %s: status=%d body=%s", row.token, got.Code, got.Body)
		}
	}
	got := rig.serve(caller.presenting(t, http.MethodPatch, "/api/v2/issues/"+key, "WORK", map[string]any{"title": "Not allowed"}))
	if got.Code != http.StatusForbidden {
		t.Fatalf("runtime mutation: status=%d body=%s", got.Code, got.Body)
	}
}

func TestAWorkDecisionSettlesAndDefersItsObligationsWithItsActions(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	settled, deferred := uuid.NewString(), uuid.NewString()
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into work_obligations
		(obligation_id, addressed_issue, kind, source_kind, source_id, owed_since, deadline, state, record_revision)
		select id::uuid, $1, 'report', 'report', id, now(), now() + interval '1 hour', 'open', 0
		from unnest($2::text[]) as id`, key, []string{settled, deferred}); err != nil {
		t.Fatal(err)
	}
	var until string
	if err := rig.database.Pool.QueryRow(t.Context(), `select to_char((now() + interval '2 hours') at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')`).Scan(&until); err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/issues/" + key + "/work-record/decisions"
	makeDecision := func(outcome string) map[string]any {
		body := workLedgerBody(revision)
		body["obligation_ids"] = []string{settled, deferred}
		body["defer"] = []any{map[string]any{"obligation_id": deferred, "until": until}}
		body["actions"] = []any{map[string]any{"action_id": uuid.NewString(), "kind": "task_terminal", "task_id": "first", "outcome": outcome, "reason": "Finished"}}
		return body
	}
	assertObligations := func(settledState string, bumped bool) {
		t.Helper()
		var settledActual, deferredActual string
		var moved bool
		if err := rig.database.Pool.QueryRow(t.Context(), `select
			(select state from work_obligations where obligation_id = $1),
			state, deadline = $3::timestamptz from work_obligations where obligation_id = $2`, settled, deferred, until).
			Scan(&settledActual, &deferredActual, &moved); err != nil {
			t.Fatal(err)
		}
		if settledActual != settledState || deferredActual != "open" || moved != bumped {
			t.Fatalf("obligations are %q and %q, deadline moved=%t; want %q and open, moved=%t", settledActual, deferredActual, moved, settledState, bumped)
		}
	}
	bad := rig.serve(caller.presenting(t, http.MethodPost, path, "architect", makeDecision("invalid")))
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid action: status=%d body=%s", bad.Code, bad.Body)
	}
	assertObligations("open", false)
	good := rig.serve(caller.presenting(t, http.MethodPost, path, "architect", makeDecision("done")))
	if good.Code != http.StatusOK {
		t.Fatalf("valid action: status=%d body=%s", good.Code, good.Body)
	}
	assertObligations("decided", true)
}

func TestA2ArchitectClaimsCustodyBeforeReadingOrDeciding(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	if _, err := rig.database.Pool.Exec(t.Context(), `update issues
		set status='in_progress', claimed_by=null, claimed_at=null where key=$1`, key); err != nil {
		t.Fatal(err)
	}
	rig.broker.Says("daemon", liveDaemonTokenOf(caller.jkt, "WORK"))
	rig.broker.Says("foreign-daemon", liveDaemonTokenOf(caller.jkt, "OUTSIDE"))
	path := "/api/v2/issues/" + key
	checkCustody := func(holder string, status int) {
		t.Helper()
		res := rig.serve(caller.presenting(t, http.MethodGet, path+"/work-record", holder, nil))
		if res.Code != status {
			t.Fatalf("%s reading the work record: status=%d body=%s, want %d", holder, res.Code, res.Body, status)
		}
		if status == http.StatusOK {
			var record engineevent.EngineWorkRecord
			if err := json.Unmarshal(res.Body.Bytes(), &record); err != nil || record.Custodian == nil || *record.Custodian != holder {
				t.Fatalf("work record does not name its architect: %s", res.Body)
			}
		}
	}
	post := func(in engineevent.EngineSessionFactRequest, token string, status int) {
		t.Helper()
		res := rig.serve(caller.presenting(t, http.MethodPost, path+"/session-facts", token, in))
		if res.Code != status {
			t.Fatalf("%s posting %s: status=%d body=%s, want %d", token, in.State, res.Code, res.Body, status)
		}
	}
	decide := func(holder string, status int) {
		t.Helper()
		res := rig.serve(caller.presenting(t, http.MethodPost, path+"/work-record/decisions", holder, workLedgerBody(revision)))
		if res.Code != status {
			t.Fatalf("%s recording its decision: status=%d body=%s, want %d", holder, res.Code, res.Body, status)
		}
	}
	checkCustody("architect", http.StatusForbidden)
	decide("architect", http.StatusForbidden)
	receipt := engineevent.EngineSessionFactRequest{
		RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
		SessionAttempt: uuid.NewString(), SessionID: new("architect"), AgentKey: new("work-architect"), Role: "architect", State: "starting", Cause: "starting",
	}
	post(receipt, "daemon", http.StatusOK)
	checkCustody("architect", http.StatusForbidden)
	receipt.RequestID, receipt.State, receipt.Cause = uuid.NewString(), "running", "running"
	post(receipt, "foreign-daemon", http.StatusForbidden)
	post(receipt, "worker", http.StatusForbidden)
	post(receipt, "daemon", http.StatusOK)
	checkCustody("architect", http.StatusForbidden)
	decide("architect", http.StatusForbidden)
	claimed := rig.serve(caller.presenting(t, http.MethodPut, path+"/claim", "architect", map[string]any{
		"actor": claimActorBody("architect", "Architect"),
	}))
	if claimed.Code != http.StatusOK {
		t.Fatalf("the proven architect's non-force claim: status=%d body=%s", claimed.Code, claimed.Body)
	}
	var status string
	if err := rig.database.Pool.QueryRow(t.Context(), `select status from issues where key=$1`, key).Scan(&status); err != nil || status != "in_progress" {
		t.Fatalf("the claim changed the issue's status to %q (%v)", status, err)
	}
	checkCustody("architect", http.StatusOK)
	checkCustody("worker", http.StatusForbidden)
	decide("worker", http.StatusForbidden)
	decide("architect", http.StatusOK)
}

func TestAWorkCancellationCommitsOneReasonToTheAssignedSession(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, state string
		delivered   bool
	}{
		{"starting", "starting", true}, {"running", "running", true}, {"undelivered", "running", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testCancellationWithSessionState(t, row.state, row.delivered)
		})
	}
}

func testCancellationWithSessionState(t *testing.T, sessionState string, delivered bool) {
	var options testServerOptions
	wantReceipt := 0
	if delivered {
		wantReceipt = 1
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/registry/worker":
			_, _ = w.Write([]byte(`{"session_id":"worker","title":"Assigned worker","dir":"/w/legion","machine_id":"m1","roles":[],"capabilities":["steer"],"last_seen":42}`))
		case "/v1/messages/send":
			if !delivered {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"event_id":"cancel-reason","recipient":"worker"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(listener.Close)
	options.envoyURL = listener.URL
	options.relay = true
	rig, caller, key, revision := newWorkLedgerRigOn(t, options)
	path := "/api/v2/issues/" + key
	decision := workLedgerBody(revision)
	decision["actions"] = []any{engineevent.EngineSessionRequestAction{
		ActionID: uuid.NewString(), Kind: "session_request", TaskID: "implementation", Role: "implementer",
		WorkLabel: "Build", Brief: "Change the implementation", Inputs: []string{},
		Checkout: engineevent.EngineCheckout{Repo: "example/project", Ref: "main"},
	}}
	started := rig.serve(caller.presenting(t, http.MethodPost, path+"/work-record/decisions", "architect", decision))
	requireWorkEngineStatus(t, started, http.StatusOK)
	answer := decodeBody[engineevent.EngineHTTPAnswer](t, started)
	var actions engineevent.EngineRequestWorkDecisionResult
	if err := json.Unmarshal(answer.Result, &actions); err != nil || len(actions.Actions) != 1 || actions.Actions[0].RequestID == nil {
		t.Fatalf("start has no session request: %s", started.Body)
	}
	requestID := *actions.Actions[0].RequestID
	rig.broker.Says("daemon", liveDaemonTokenOf(caller.jkt, "WORK"))
	fact := engineevent.EngineSessionFactRequest{
		RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
		RequestIDOfSession: &requestID, SessionAttempt: uuid.NewString(), SessionID: new("worker"),
		Role: "implementer", State: "starting", Cause: "starting", AgentKey: new("worker"),
	}
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPost, path+"/session-facts", "daemon", fact)), http.StatusOK)
	if sessionState == "running" {
		fact.RequestID, fact.State, fact.Cause = uuid.NewString(), "running", "running"
		requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPost, path+"/session-facts", "daemon", fact)), http.StatusOK)
	}
	cancel := workLedgerBody(revision)
	cancel["expected_record_revision"] = 1
	const reason = "The upstream change has replaced this work."
	cancel["actions"] = []any{map[string]any{
		"action_id": uuid.NewString(), "kind": "session_cancel", "request_id": requestID, "reason": reason,
	}}
	first := rig.serve(caller.presenting(t, http.MethodPost, path+"/work-record/decisions", "architect", cancel))
	requireWorkEngineStatus(t, first, http.StatusOK)
	retry := rig.serve(caller.presenting(t, http.MethodPost, path+"/work-record/decisions", "architect", cancel))
	requireSameWorkAnswer(t, first, retry)
	var state string
	var messages, facts int
	var projected bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select state,
		       (select count(*) from messages m join message_deliveries d on d.message_id = m.id
		        where m.id = $1::text::uuid and m.body = $2 and m.target = 'session:worker' and d.attempt = 1),
		       (select count(*) from events where issue_key = $3 and type = 'work.session_cancelled'),
		       exists (select 1 from events where issue_key = $3 and type = 'work.session_cancelled'
		               and engine_payload->'payload'->>'request_id' = $1 and not (engine_payload->'payload' ? 'reason'))
		from work_session_requests where request_id = $1::text::uuid
	`, requestID, reason, key).Scan(&state, &messages, &facts, &projected); err != nil {
		t.Fatal(err)
	}
	if state != "cancelled" || messages != 1 || facts != 1 || !projected {
		t.Fatalf("request state=%s, reason deliveries=%d, cancel events=%d, reason-free engine projection=%t", state, messages, facts, projected)
	}
	var receipts int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key=$1
		and type='work.session_cancel_delivered' and engine_payload->'payload' = jsonb_build_object('request_id',$2::text,'record_revision',2)`,
		key, requestID).Scan(&receipts); err != nil || receipts != wantReceipt {
		t.Fatalf("the cancel reason produced %d take receipts, want %d (%v)", receipts, wantReceipt, err)
	}
}

func TestAQualifiedRequestCreditsTheOriginalClaimedTask(t *testing.T) {
	t.Parallel()
	rig, caller, parent, revision := newWorkLedgerRig(t)
	original := createChildIssue(t, rig.handler, "WORK", parent, "Original work")
	source := original.Key
	other := createChildIssue(t, rig.handler, "WORK", parent, "Other team").Key
	for _, name := range []string{"source", "other"} {
		token := liveNamedToken(caller.jkt)
		token.Session, token.Projects = name, []string{"WORK"}
		rig.broker.Says(name, token)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update issues set mode = 'a2', claimed_by = jsonb_build_object('kind','session','id',case when key = $1 then 'source' else 'other' end),
		       claimed_at = now() where key in ($1,$2)
	`, source, other); err != nil {
		t.Fatal(err)
	}
	send := func(issue, actor, kind string, recordRevision int, action map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		body := workLedgerBody(revision)
		body["expected_record_revision"] = recordRevision
		action["kind"], action["action_id"] = kind, uuid.NewString()
		body["actions"] = []any{action}
		return rig.serve(caller.presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/work-record/decisions", actor, body))
	}
	plan := func(tasks ...map[string]any) map[string]any {
		for _, task := range tasks {
			if _, ok := task["needs"]; !ok {
				task["needs"] = []any{}
			}
			if _, ok := task["sub_owner"]; !ok {
				task["sub_owner"] = nil
			}
			task["text"], task["merges"], task["checkout"] = task["task_id"], false, nil
			task["steps"], task["pull_requests"] = []any{}, []any{}
		}
		return map[string]any{"source": "architect", "plan_revision": 1, "document_ref": nil, "tasks": tasks, "roles": []any{}, "dispositions": []any{}}
	}
	requireWorkEngineStatus(t, send(source, "source", "plan_select", 0, plan(
		map[string]any{"task_id": "original"}, map[string]any{"task_id": "unrelated"})), http.StatusOK)
	qualified := func() map[string]any {
		return map[string]any{"task_issue_key": source, "task_id": "original", "role": "implementer", "brief": "Run the original task",
			"model": nil, "agent_key": nil, "work_label": "Original work", "inputs": []any{},
			"checkout": engineevent.EngineCheckout{Repo: "example/project", Ref: "main"}}
	}
	refusedStart := func(reply *httptest.ResponseRecorder, resultKey, value string) {
		t.Helper()
		requireWorkWriterRefused(t, reply)
		answer := decodeBody[engineevent.EngineHTTPAnswer](t, reply)
		var detail map[string]string
		if err := json.Unmarshal(answer.Result, &detail); err != nil || detail[resultKey] != value {
			t.Fatalf("missing safe refusal detail %s=%s: %s", resultKey, value, reply.Body)
		}
	}
	badNeed := plan(map[string]any{"task_id": "waiting", "needs": []any{map[string]any{"issue_key": source, "task_id": "not-selected"}}})
	notAChild := plan(map[string]any{"task_id": "waiting", "sub_owner": map[string]any{"child_issue": source}})
	for _, bad := range []struct {
		issue, actor string
		plan         map[string]any
	}{{parent, "architect", badNeed}, {other, "other", notAChild}} {
		got := send(bad.issue, bad.actor, "plan_select", 0, bad.plan)
		requireWorkEngineStatus(t, got, http.StatusConflict)
		answer := decodeBody[engineevent.EngineHTTPAnswer](t, got)
		var detail engineevent.EngineRequestPlanCannotRunResult
		if err := json.Unmarshal(answer.Result, &detail); err != nil || detail.Detail != "unresolved_need" {
			t.Fatalf("unresolved reference should identify the refusal: %s", got.Body)
		}
	}
	requireWorkWriterRefused(t, send(other, "other", "session_request", 0, qualified()))
	need := func() map[string]any {
		return plan(map[string]any{"task_id": "dependent", "needs": []any{map[string]any{"issue_key": source, "task_id": "original"}}})
	}
	requireWorkEngineStatus(t, send(parent, "architect", "plan_select", 0, need()), http.StatusOK)
	requireWorkEngineStatus(t, send(other, "other", "plan_select", 0, need()), http.StatusOK)
	refusedStart(send(other, "other", "session_request", 1, qualified()), "holder_issue", parent)
	subChild := createChildIssue(t, rig.handler, "WORK", source, "Requested child").Key
	subPlan := plan(map[string]any{"task_id": "original", "sub_owner": map[string]any{"child_issue": subChild}})
	refusedStart(send(source, "source", "plan_select", 1, subPlan), "holder_issue", parent)
	if _, err := rig.database.Pool.Exec(t.Context(), `delete from work_task_claims where source_issue=$1 and task_id='original'`, source); err != nil {
		t.Fatal(err)
	}
	refusedRewrite := send(source, "architect", "plan_select", 1, plan(map[string]any{"task_id": "not-the-original-plan"}))
	requireWorkEngineStatus(t, refusedRewrite, http.StatusForbidden)
	if _, err := rig.database.Pool.Exec(t.Context(), `update projects set gated_steps = array['spec'] where key = 'WORK'`); err != nil {
		t.Fatal(err)
	}
	parentRead := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+parent, nil, "alice")
	parentSpec := decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, parentRead).PrimaryArtifactID
	reviewDocument(t, rig.handler, parentSpec, "alice", "approved", "")
	refusedStart(send(parent, "architect", "session_request", 1, qualified()), "condition", "source_approval_pending")
	reviewDocument(t, rig.handler, original.PrimaryArtifactID, "alice", "approved", "")
	if _, err := rig.database.Pool.Exec(t.Context(), `update work_tasks set state='done' where issue_key=$1 and task_id='original'`, source); err != nil {
		t.Fatal(err)
	}
	refusedStart(send(parent, "architect", "session_request", 1, qualified()), "condition", "task_not_open")
	if _, err := rig.database.Pool.Exec(t.Context(), `with reset as (update work_tasks set state='open' where issue_key=$1 and task_id='original')
		update work_plans set tasks=jsonb_set(tasks,'{0,needs}','[{"task_id":"unrelated"}]') where issue_key=$1`, source); err != nil {
		t.Fatal(err)
	}
	refusedStart(send(parent, "architect", "session_request", 1, qualified()), "condition", "prerequisites_not_done")
	if _, err := rig.database.Pool.Exec(t.Context(), `update work_tasks set state='done' where issue_key=$1 and task_id='unrelated'`, source); err != nil {
		t.Fatal(err)
	}
	started := send(parent, "architect", "session_request", 1, qualified())
	requireWorkEngineStatus(t, started, http.StatusOK)
	answer := decodeBody[engineevent.EngineHTTPAnswer](t, started)
	var result engineevent.EngineRequestWorkDecisionResult
	if err := json.Unmarshal(answer.Result, &result); err != nil || len(result.Actions) != 1 || result.Actions[0].RequestID == nil {
		t.Fatalf("no qualified work request: %s", started.Body)
	}
	requestID, attempt := result.Actions[0].RequestID, uuid.NewString()
	path := "/api/v2/issues/" + parent
	rig.broker.Says("daemon", liveDaemonTokenOf(caller.jkt, "WORK"))
	fact := engineevent.EngineSessionFactRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
		RequestIDOfSession: requestID, SessionAttempt: attempt, SessionID: new("worker"), AgentKey: new("worker"),
		Role: "implementer", State: "running", Cause: "running"}
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPost, path+"/session-facts", "daemon", fact)), http.StatusOK)
	dropNeed := func(revision int) {
		t.Helper()
		replacement := plan(map[string]any{"task_id": "dependent"})
		replacement["plan_revision"] = revision
		requireWorkEngineStatus(t, send(parent, "architect", "plan_select", revision-1, replacement), http.StatusOK)
	}
	dropNeed(3)
	var holdsClaim bool
	readClaim := func(want bool) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(t.Context(), `select exists(select 1 from live_work_task_claims
			where source_issue=$1 and task_id='original' and claimant_issue=$2)`, source, parent).Scan(&holdsClaim); err != nil || holdsClaim != want {
			t.Fatalf("live claim=%t, want %t (%v)", holdsClaim, want, err)
		}
	}
	readClaim(true)
	report := engineevent.EngineWorkReportRequest{RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision,
		SessionRequestID: *requestID, SessionAttempt: &attempt, WorkRound: 1, Outcome: "pass",
		Evidence: engineevent.EngineReportEvidence{PullRequests: []engineevent.EnginePullRequestHead{}}, Attests: []string{}, FailedTasks: []string{}}
	if _, err := rig.database.Pool.Exec(t.Context(), `delete from work_task_claims where source_issue = $1 and task_id = 'original'`, source); err != nil {
		t.Fatal(err)
	}
	requireWorkWriterRefused(t, rig.serve(caller.presenting(t, http.MethodPost, path+"/work-record/reports", "worker", report)))
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into work_task_claims (source_issue, task_id, claimant_issue) values ($1, 'original', $2)`, source, parent); err != nil {
		t.Fatal(err)
	}
	postReport := func() *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodPost, path+"/work-record/reports", "worker", report))
	}
	committed := postReport()
	requireWorkEngineStatus(t, committed, http.StatusOK)
	read := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/issues/"+source+"/work-record", "source", nil))
	requireWorkEngineStatus(t, read, http.StatusOK)
	record := decodeBody[engineevent.EngineWorkRecord](t, read)
	if record.ArchitectKind == nil || *record.ArchitectKind != "child" {
		t.Fatalf("the issue's parent did not determine its architect kind: %s", read.Body)
	}
	if len(record.Reports) != 1 || record.Reports[0].TaskID != "original" || record.Reports[0].RequestID != *requestID ||
		len(record.Tasks) != 2 || record.Tasks[1].TaskID != "unrelated" || record.Tasks[1].LastMovementAt != nil ||
		len(record.SessionRequests) != 1 || len(record.SessionFacts) != 1 {
		t.Fatalf("the original report or unrelated task changed: %s", read.Body)
	}
	claimant := rig.serve(caller.presenting(t, http.MethodGet, path+"/work-record", "architect", nil))
	requireWorkEngineStatus(t, claimant, http.StatusOK)
	claimed := decodeBody[engineevent.EngineWorkRecord](t, claimant)
	if claimed.ArchitectKind == nil || *claimed.ArchitectKind != "root" {
		t.Fatalf("the issue without a parent is not a root: %s", claimant.Body)
	}
	if len(claimed.Tasks) != 1 || claimed.Tasks[0].TaskID != "dependent" || len(claimed.Reports) != 1 || len(claimed.Tasks[0].Steps) != 0 {
		t.Fatalf("claimant copied original work into its own tasks: %s", claimant.Body)
	}
	if len(claimed.SessionRequests) != 1 || claimed.SessionRequests[0].RequestID != *requestID ||
		claimed.SessionRequests[0].TaskIssueKey == nil || *claimed.SessionRequests[0].TaskIssueKey != source {
		t.Fatalf("claimant cannot resume the request it made: %s", claimant.Body)
	}
	dropNeed(4)
	readClaim(false)
	requireSameWorkAnswer(t, committed, postReport())
}

func TestAWorkingIssueChangesManagersOnlyAfterItsHolderAcknowledges(t *testing.T) {
	t.Parallel()
	rig, caller, parent, revision := newWorkLedgerRig(t)
	const sourceRepo = "example/project"
	const targetRepo = "example/receiving-team"
	setDefaultRepository(t, rig.handler, "WORK", sourceRepo)
	sourceAdvance := createTestPriority(t, rig.handler, map[string]any{
		"id": "original-goal", "title": "Original goal", "owner": "alice",
	}, "alice").ID
	requireWorkEngineStatus(t, dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+parent,
		map[string]any{"priority": 0, "advances": []string{sourceAdvance}}, "alice"), http.StatusOK)
	issue := createChildIssue(t, rig.handler, "WORK", parent, "Keep the original record").Key
	receiving := createAdvancingIssue(t, rig.handler, map[string]any{
		"project": "WORK", "title": "Receiving team", "repo": targetRepo, "priority": 3,
	}, "alice")
	target := receiving.Key
	if receiving.ResolvedRepo == nil || *receiving.ResolvedRepo != targetRepo ||
		receiving.ResolvedPriority == nil || *receiving.ResolvedPriority != 3 {
		t.Fatalf("the receiving issue needs a different repository and priority: %+v", receiving)
	}
	loadSource := func() model.Issue {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+issue, nil, "alice")
		requireWorkEngineStatus(t, response, http.StatusOK)
		return decodeBody[model.Issue](t, response)
	}
	before := loadSource()
	if before.Repo != nil || before.ResolvedRepo == nil || *before.ResolvedRepo != sourceRepo {
		t.Fatalf("the source must inherit %q before handover: %+v", sourceRepo, before)
	}
	requireInheritedWorkMetadata(t, before, 0, sourceAdvance)
	token := liveNamedToken(caller.jkt)
	token.Session, token.Projects = "outgoing-owner", []string{"WORK"}
	rig.broker.Says(token.Session, token)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update issues set mode = 'a2', status = 'in_progress', claimed_at = now(),
		  claimed_by = jsonb_build_object('kind','session','id',case when key = $1 then 'outgoing-owner' else 'architect' end)
		where key in ($1,$2)
	`, issue, target); err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/issues/" + issue
	set := map[string]any{"request_id": uuid.NewString(), "run_epoch": 1, "mode_epoch": 1, "authority_epoch": 1,
		"expected_revision": revision, "expected_record_revision": 0, "verification_version": 1, "delivers": "repository",
		"pull_requests": []any{map[string]any{"repo": sourceRepo, "number": 44, "task_id": "first", "carrier_issue": issue}}}
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPut, path+"/work-record/delivery-set", "outgoing-owner", set)), http.StatusOK)
	move := func() *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodPatch, path, "architect", map[string]any{"parent": target}))
	}
	requireWorkEngineStatus(t, move(), http.StatusForbidden)
	decision := workLedgerBody(revision)
	decision["expected_record_revision"] = 1
	decision["actions"] = []any{map[string]any{"action_id": uuid.NewString(), "kind": "handover_acknowledge", "parent_issue": target}}
	ack := rig.serve(caller.presenting(t, http.MethodPost, path+"/work-record/decisions", "outgoing-owner", decision))
	requireWorkEngineStatus(t, ack, http.StatusOK)
	requireWorkEngineStatus(t, move(), http.StatusOK)
	after := loadSource()
	if after.ResolvedRepo == nil {
		t.Fatalf("handover cleared resolved_repo %q", sourceRepo)
	}
	if got := *after.ResolvedRepo; got != sourceRepo {
		t.Fatalf("handover changed resolved_repo from %q to %q", sourceRepo, got)
	}
	requireKeptWorkMetadata(t, before, after)
	read := func(actor string) *httptest.ResponseRecorder {
		return rig.serve(caller.presenting(t, http.MethodGet, path+"/work-record", actor, nil))
	}
	requireWorkEngineStatus(t, read("outgoing-owner"), http.StatusForbidden)
	updated := read("architect")
	requireWorkEngineStatus(t, updated, http.StatusOK)
	record := decodeBody[engineevent.EngineWorkRecord](t, updated)
	var linked string
	if err := rig.database.Pool.QueryRow(t.Context(), `select parent_key from issues where key = $1`, issue).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != target || record.IssueKey != issue || record.DeliverySet == nil || len(record.DeliverySet.PullRequests) != 1 ||
		record.DeliverySet.PullRequests[0].Number != 44 || record.DeliverySet.PullRequests[0].TaskID != "first" {
		t.Fatalf("takeover changed work or lost its new parent: parent %s, work record %s", linked, updated.Body)
	}
}

func requireInheritedWorkMetadata(t *testing.T, issue model.Issue, priority int, advance string) {
	t.Helper()
	if issue.Priority != nil || issue.ResolvedPriority == nil || *issue.ResolvedPriority != priority ||
		!slices.Contains(issue.Advances, model.IssueAdvance{ID: advance, Inherited: true}) {
		t.Fatalf("the source must inherit priority %d and advances %q: %+v", priority, advance, issue)
	}
}

func requireKeptWorkMetadata(t *testing.T, before, after model.Issue) {
	t.Helper()
	if after.ResolvedPriority == nil {
		t.Errorf("adoption cleared the source's resolved priority %d", *before.ResolvedPriority)
	} else if *after.ResolvedPriority != *before.ResolvedPriority {
		t.Errorf("adoption changed resolved priority from %d to %d", *before.ResolvedPriority, *after.ResolvedPriority)
	}
	for _, advance := range before.Advances {
		if !slices.ContainsFunc(after.Advances, func(got model.IssueAdvance) bool { return got.ID == advance.ID }) {
			t.Errorf("adoption lost advances %q: got %+v", advance.ID, after.Advances)
		}
	}
}

func TestTakeInLeavesTheChildFreeToStartAndReport(t *testing.T) {
	t.Parallel()
	rig, caller, parent, revision := newWorkLedgerRigOn(t, testServerOptions{parentStatusRuleProjects: []string{"WORK"}})
	const sourceRepo = "example/project"
	const parentRepo = "example/receiving-team"
	setDefaultRepository(t, rig.handler, "WORK", sourceRepo)
	sourceAdvance := createTestPriority(t, rig.handler, map[string]any{
		"id": "source-goal", "title": "Source goal", "owner": "alice",
	}, "alice").ID
	parentAdvance := createTestPriority(t, rig.handler, map[string]any{
		"id": "receiving-goal", "title": "Receiving goal", "owner": "alice",
	}, "alice").ID
	origin := createAdvancingIssue(t, rig.handler, map[string]any{
		"project": "WORK", "title": "Source team", "priority": 2, "advances": []string{sourceAdvance},
	}, "alice")
	parentPatch := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+parent,
		map[string]any{"repo": parentRepo, "labels": []string{"legion"}, "priority": 3, "advances": []string{parentAdvance}}, "alice")
	requireWorkEngineStatus(t, parentPatch, http.StatusOK)
	if got := decodeBody[model.Issue](t, parentPatch).ResolvedRepo; got == nil || *got != parentRepo {
		t.Fatalf("the receiving issue does not resolve to %q: %s", parentRepo, parentPatch.Body)
	}
	created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "WORK", "title": "Unstarted work", "parent": origin.Key, "labels": []string{"legion"},
	}, "alice")
	requireWorkEngineStatus(t, created, http.StatusCreated)
	before := decodeBody[model.Issue](t, created)
	if before.Repo != nil || before.ResolvedRepo == nil || *before.ResolvedRepo != sourceRepo {
		t.Fatalf("the source must inherit %q before take-in: %s", sourceRepo, created.Body)
	}
	requireInheritedWorkMetadata(t, before, 2, sourceAdvance)
	child := before.Key
	if _, err := rig.database.Pool.Exec(t.Context(), `update issues set mode = 'a2',
		status = case when key = $1 then 'triage' else 'in_progress' end where key in ($1, $2)`, child, parent); err != nil {
		t.Fatal(err)
	}
	token := liveNamedToken(caller.jkt)
	token.Session, token.Projects = "child-architect", []string{"WORK"}
	rig.broker.Says(token.Session, token)
	rig.broker.Says("daemon", liveDaemonTokenOf(caller.jkt, "WORK"))
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPut,
		"/api/v2/issues/"+parent+"/role-holder-session-set", "daemon", map[string]any{
			"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: "architect"}},
		})), http.StatusOK)

	childIssuePath := "/api/v1/issues/" + child
	requireP0Refusal(t, rig.serve(caller.presenting(t, http.MethodPatch, childIssuePath, "architect", map[string]any{
		"parent": parent, "priority": 0,
	})))
	moved := rig.serve(caller.presenting(t, http.MethodPatch, childIssuePath, "architect", map[string]any{"parent": parent}))
	requireWorkEngineStatus(t, moved, http.StatusOK)
	admissionInput := decodeBody[model.Issue](t, moved)
	if admissionInput.Parent == nil || *admissionInput.Parent != parent || admissionInput.Status != "triage" {
		t.Fatalf("take-in must attach the child without starting it: %s", moved.Body)
	}
	if admissionInput.Claim != nil {
		t.Fatalf("take-in claimed the unstarted child for %q", admissionInput.Claim.Actor.ID)
	}
	if admissionInput.ResolvedRepo == nil {
		t.Fatalf("take-in cleared resolved_repo %q", sourceRepo)
	}
	if got := *admissionInput.ResolvedRepo; got != sourceRepo {
		t.Fatalf("take-in changed resolved_repo from %q to %q", sourceRepo, got)
	}
	requireKeptWorkMetadata(t, before, admissionInput)
	if !slices.Contains(admissionInput.Advances, model.IssueAdvance{ID: parentAdvance, Inherited: true}) {
		t.Errorf("the child does not advance the receiving team's goal: %+v", admissionInput.Advances)
	}

	childPath := "/api/v2/issues/" + child
	parentWork := "/api/v2/issues/" + parent + "/work-record"
	decision := workLedgerBody(revision)
	decision["actions"] = []any{engineevent.EnginePlanSelectAction{
		ActionID: uuid.NewString(), Kind: "plan_select", PlanRevision: 1, Source: "architect",
		Tasks: []engineevent.EnginePlanSelectionTask{{TaskID: "subsystem", SubOwner: &engineevent.EnginePlanSubOwner{ChildIssue: child},
			Needs: []engineevent.EnginePlanNeed{}, Steps: []engineevent.EnginePlanSelectionStep{}, PullRequests: []engineevent.EngineEventPullRequest{}}},
		Roles: []engineevent.EnginePlanRole{}, Dispositions: []engineevent.EnginePlanDisposition{},
	}}
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPost, parentWork+"/decisions", "architect", decision)), http.StatusOK)
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPatch, childIssuePath, "worker", map[string]any{"status": "todo"})), http.StatusForbidden)
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPatch, childIssuePath, "architect", map[string]any{"status": "todo"})), http.StatusOK)
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPatch, childIssuePath, "daemon", map[string]any{"status": "in_progress"})), http.StatusForbidden)
	readSnapshot := func() engineevent.EngineSnapshotIssue {
		t.Helper()
		response := rig.serve(caller.presenting(t, http.MethodGet, "/api/v2/engine/snapshot?project=WORK", "daemon", nil))
		requireWorkEngineStatus(t, response, http.StatusOK)
		return e7Issue(t, decodeBody[engineevent.EngineSnapshot](t, response), child)
	}
	candidate := readSnapshot()
	grant := engineevent.EngineAdmissionGrantRequest{
		RequestID: uuid.NewString(), RunEpoch: candidate.RunEpoch, ModeEpoch: candidate.ModeEpoch,
		ExpectedRevision: candidate.Revision, EligibilityRevision: candidate.EligibilityRevision,
		AuthorityEpoch: json.RawMessage("null"), SlotReservationID: uuid.NewString(),
	}
	admitted := rig.serve(caller.presenting(t, http.MethodPost, childPath+"/admission-grants", "daemon", grant))
	requireWorkEngineStatus(t, admitted, http.StatusOK)
	if got := readSnapshot(); got.Status != "in_progress" {
		t.Fatalf("the child was not admitted: %+v", got)
	}
	requireWorkEngineStatus(t, rig.serve(caller.presenting(t, http.MethodPut, childPath+"/claim", token.Session, map[string]any{
		"actor": claimActorBody(token.Session, "Child architect"),
	})), http.StatusOK)
	childRead := rig.serve(caller.presenting(t, http.MethodGet, childPath+"/work-record", token.Session, nil))
	requireWorkEngineStatus(t, childRead, http.StatusOK)
	childRecord := decodeBody[engineevent.EngineWorkRecord](t, childRead)
	if childRecord.Custodian == nil || *childRecord.Custodian != token.Session ||
		len(childRecord.SubOwnerOf) != 1 || childRecord.SubOwnerOf[0].ParentIssue != parent || childRecord.SubOwnerOf[0].TaskID != "subsystem" {
		t.Fatalf("the child's own architect did not receive the parent task: %s", childRead.Body)
	}
	requestID := childRecord.SubOwnerOf[0].RequestID
	report := engineevent.EngineWorkReportRequest{
		RequestID: uuid.NewString(), RunEpoch: 1, ModeEpoch: 1, ExpectedRevision: revision, AuthorityEpoch: new(int64(1)),
		SessionRequestID: requestID, WorkRound: 1, Outcome: "pass", Summary: "Joined and passed",
		Evidence: engineevent.EngineReportEvidence{PullRequests: []engineevent.EnginePullRequestHead{}},
		Attests:  []string{}, FailedTasks: []string{},
	}
	posted := rig.serve(caller.presenting(t, http.MethodPost, parentWork+"/reports", token.Session, report))
	requireWorkEngineStatus(t, posted, http.StatusOK)
	parentRead := rig.serve(caller.presenting(t, http.MethodGet, parentWork, "architect", nil))
	requireWorkEngineStatus(t, parentRead, http.StatusOK)
	parentRecord := decodeBody[engineevent.EngineWorkRecord](t, parentRead)
	if len(parentRecord.Reports) != 1 || parentRecord.Reports[0].RequestID != requestID || parentRecord.Reports[0].Outcome != "pass" ||
		parentRecord.Reports[0].Late || parentRecord.Reports[0].Author.Session != token.Session {
		t.Fatalf("the parent did not credit the child architect's report: %s", parentRead.Body)
	}
}
