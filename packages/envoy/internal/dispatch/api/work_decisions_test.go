package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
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
