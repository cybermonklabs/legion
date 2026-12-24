package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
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
	settled := uuid.NewString()
	const (
		deferred      = "3c000000-0000-4000-8000-000000000003"
		deferredAlias = "3C000000-0000-4000-8000-000000000003"
	)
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
		body["obligation_ids"] = []string{settled, deferredAlias}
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
			t.Fatalf("distinct obligation is %q; obligation %s listed for settlement as %s is %q (deadline moved=%t); want %q and open (deadline moved=%t)",
				settledActual, deferred, deferredAlias, deferredActual, moved, settledState, bumped)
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
	t.Logf("the deferral of %s stays open when listed for settlement as %s", deferred, deferredAlias)
}

func TestWorkDecisionPublishesOnlyItsFinalObligationDeferrals(t *testing.T) {
	t.Parallel()
	rig, caller, key, revision := newWorkLedgerRig(t)
	rig.broker.Says("daemon", liveDaemonTokenOf(caller.jkt, "WORK"))
	const (
		repeated = "1a000000-0000-4000-8000-000000000001"
		other    = "2b000000-0000-4000-8000-000000000002"
		settled  = "3c000000-0000-4000-8000-000000000003"
		owed     = "2030-01-01T00:00:00Z"
		initial  = "2030-01-01T01:00:00Z"
		early    = "2030-01-01T02:00:00Z"
		middle   = "2030-01-01T03:00:00Z"
		late     = "2030-01-01T04:00:00Z"
	)
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into work_obligations
		(obligation_id, addressed_issue, kind, source_kind, source_id, owed_since, deadline, state, record_revision)
		select id::uuid, $1, 'report', 'report', id, $3::text::timestamptz, $4::text::timestamptz, 'open', 0
		from unnest($2::text[]) as id`, key, []string{repeated, other, settled}, owed, initial); err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/issues/" + key + "/work-record"
	var settlements []string
	readDeferrals := func(after int64) ([]engineevent.EngineObligationDeferral, int64) {
		t.Helper()
		var deferrals []engineevent.EngineObligationDeferral
		for {
			read := fmt.Sprintf("/api/v2/engine/events?project=WORK&limit=1&after=%d", after)
			got := rig.serve(caller.presenting(t, http.MethodGet, read, "daemon", nil))
			requireTaken(t, "read one journal event", got, http.StatusOK)
			page := decodeBody[engineevent.EngineEventsPage](t, got)
			if len(page.Events) == 0 {
				return deferrals, after
			}
			if len(page.Events) != 1 || page.NextAfter <= after {
				t.Fatalf("journal page after %d: %s", after, got.Body)
			}
			after = page.NextAfter
			var event engineevent.WorkObligationOpenedEngine
			if err := json.Unmarshal(page.Events[0], &event); err != nil {
				t.Fatal(err)
			}
			if event.Type == "work.obligation_decided" && event.IssueKey == key {
				var decided engineevent.WorkObligationDecidedEngine
				if err := json.Unmarshal(page.Events[0], &decided); err != nil {
					t.Fatal(err)
				}
				settlements = append(settlements, decided.Payload.ObligationID)
			}
			if event.Type == "work.obligation_opened" && event.IssueKey == key {
				if event.EventSeq != after || event.Payload.OwedSince != owed {
					t.Fatalf("unexpected obligation fact: %s", page.Events[0])
				}
				t.Logf("journal event %d: %s until %s", event.EventSeq, event.Payload.ObligationID, event.Payload.Deadline)
				deferrals = append(deferrals, engineevent.EngineObligationDeferral{ObligationID: event.Payload.ObligationID, Until: event.Payload.Deadline})
			}
		}
	}
	assertDeadline := func(id, want string, wantRevision int64) {
		t.Helper()
		var deadline time.Time
		var state string
		var recordRevision int64
		if err := rig.database.Pool.QueryRow(t.Context(), `select deadline, state, record_revision from work_obligations where obligation_id=$1`,
			id).Scan(&deadline, &state, &recordRevision); err != nil {
			t.Fatal(err)
		}
		if actual := deadline.UTC().Format(time.RFC3339Nano); actual != want || state != "open" || recordRevision != wantRevision {
			t.Fatalf("obligation %s: deadline=%s state=%s revision=%d; want %s, open, %d", id, actual, state, recordRevision, want, wantRevision)
		}
		t.Logf("stored obligation %s: deadline=%s revision=%d", id, want, recordRevision)
	}
	_, start := readDeferrals(0)
	batch := []engineevent.EngineObligationDeferral{
		{ObligationID: "1A000000-0000-4000-8000-000000000001", Until: early},
		{ObligationID: "2B000000-0000-4000-8000-000000000002", Until: middle},
		{ObligationID: "1A000000-0000-4000-8000-000000000001", Until: late},
	}
	invalid := workLedgerBody(revision)
	badBatch := slices.Clone(batch)
	badBatch[0].Until = "not-a-date"
	invalid["defer"] = badBatch
	got := rig.serve(caller.presenting(t, http.MethodPost, path+"/decisions", "architect", invalid))
	requireTaken(t, "refuse the invalid superseded deadline", got, http.StatusBadRequest)
	assertDeadline(repeated, initial, 0)
	if events, after := readDeferrals(start); len(events) != 0 || after != start {
		t.Fatalf("invalid decision changed the journal: %v, cursor %d -> %d", events, start, after)
	}

	body := workLedgerBody(revision)
	body["obligation_ids"] = []string{repeated, other, "3C000000-0000-4000-8000-000000000003"}
	body["defer"] = batch
	send := func(body map[string]any) engineevent.EngineHTTPAnswer {
		t.Helper()
		got := rig.serve(caller.presenting(t, http.MethodPost, path+"/decisions", "architect", body))
		requireTaken(t, "commit the deferral decision", got, http.StatusOK)
		answer := decodeBody[engineevent.EngineHTTPAnswer](t, got)
		if answer.Answer != "committed" || answer.RequestID != body["request_id"] {
			t.Fatalf("unexpected answer: %s", got.Body)
		}
		return answer
	}
	answer := send(body)
	retry := send(body)
	if retry.CurrentRevision != answer.CurrentRevision {
		t.Fatalf("exact retry advanced the issue from revision %d to %d", answer.CurrentRevision, retry.CurrentRevision)
	}
	body["defer"] = []engineevent.EngineObligationDeferral{batch[0], batch[1], {ObligationID: repeated, Until: late}}
	changed := rig.serve(caller.presenting(t, http.MethodPost, path+"/decisions", "architect", body))
	requireTaken(t, "same request ID with different bytes", changed, http.StatusConflict)
	refusal := decodeBody[engineevent.EngineHTTPAnswer](t, changed)
	if refusal.Reason == nil || *refusal.Reason != "request_id_reused" {
		t.Errorf("different spelling of the same decision was not refused: %+v", refusal)
	}
	got = rig.serve(caller.presenting(t, http.MethodGet, path, "architect", nil))
	requireTaken(t, "read the submitted decision", got, http.StatusOK)
	decisions := decodeBody[engineevent.EngineWorkRecord](t, got).Decisions
	if len(decisions) != 1 || decisions[0].DecisionID != answer.RequestID || !slices.Equal(decisions[0].Defer, batch) {
		t.Fatalf("stored decisions: %+v; want request %s with the original deferrals %v", decisions, answer.RequestID, batch)
	}
	assertDeadline(repeated, late, 1)
	assertDeadline(other, middle, 1)
	events, after := readDeferrals(start)
	if want := []engineevent.EngineObligationDeferral{{ObligationID: other, Until: middle}, {ObligationID: repeated, Until: late}}; !slices.Equal(events, want) {
		t.Errorf("journal deferrals from one decision = %v, want only %v", events, want)
	}
	if !slices.Equal(settlements, []string{settled}) {
		t.Errorf("journal settlements = %v, want one with ID %s", settlements, settled)
	}

	separate := workLedgerBody(answer.CurrentRevision)
	separate["expected_record_revision"] = 1
	separate["defer"] = []engineevent.EngineObligationDeferral{{ObligationID: repeated, Until: early}}
	send(separate)
	assertDeadline(repeated, early, 2)
	events, _ = readDeferrals(after)
	if want := []engineevent.EngineObligationDeferral{{ObligationID: repeated, Until: early}}; !slices.Equal(events, want) {
		t.Fatalf("journal deferrals from a separate decision = %v, want %v", events, want)
	}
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

func TestWorkObligationWriterHonorsPostgresUUIDAliases(t *testing.T) {
	t.Parallel()
	trace := &markedStatements{}
	rig, _, key, _ := newWorkLedgerRigOn(t, testServerOptions{tracer: trace})
	s := rig.served
	ctx := context.WithValue(t.Context(), countedRead{}, true)
	const id = "1a000000-0000-4000-8000-000000000001"
	const early, late = "2030-01-01T01:00:00Z", "2030-01-01T02:00:00Z"
	if _, err := rig.database.Pool.Exec(ctx, `insert into work_obligations
		(obligation_id, addressed_issue, kind, source_kind, source_id, owed_since, deadline, state, record_revision)
		values ($1::text::uuid, $2, 'report', 'report', $1, now(), now(), 'open', 0)`, id, key); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, first string
		valid       bool
	}{
		{"compact superseded by braces", "1A000000000040008000000000000001", true},
		{"non-Postgres URN superseded by braces", "urn:uuid:" + id, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			issue, err := scanEngineIssue(tx.QueryRow(ctx, `select `+engineIssueColumns+` from issues where key = $1`, key))
			if err != nil {
				t.Fatal(err)
			}
			decision := engineevent.EngineWorkDecision{DecisionID: uuid.NewString(), RecordRevision: 1,
				ObligationIDs: []string{id}, Defer: []engineevent.EngineObligationDeferral{
					{ObligationID: tc.first, Until: early},
					{ObligationID: "{1A000000-0000-4000-8000-000000000001}", Until: late},
				}}
			trace.take()
			err = s.disposeWorkObligations(ctx, tx, issue, model.Actor{Kind: "session", ID: "architect", Proven: true}, decision, nil)
			if !tc.valid {
				if pgErr, ok := err.(*pgconn.PgError); !ok || pgErr.Code != "22P02" {
					t.Fatalf("non-Postgres UUID spelling returned %v, want invalid UUID syntax from PostgreSQL", err)
				}
				return
			}
			queries := trace.take()
			casts := 0
			for _, query := range queries {
				statement := strings.TrimSpace(strings.ToLower(query))
				if strings.HasPrefix(statement, "select ") && strings.Contains(statement, "::uuid") {
					casts++
				}
			}
			if casts != 1 {
				t.Errorf("validated aliases in %d separate cast queries, want one batch cast: %v", casts, queries)
			}
			if err != nil {
				t.Fatal(err)
			}
			var state string
			var deadline time.Time
			if err := tx.QueryRow(ctx, `select state, deadline from work_obligations where obligation_id = $1`, id).Scan(&state, &deadline); err != nil {
				t.Fatal(err)
			}
			if state != "open" || deadline.UTC().Format(time.RFC3339) != late {
				t.Fatalf("alias deferrals left state %q due %s; want open due %s", state, deadline, late)
			}
		})
	}
}
