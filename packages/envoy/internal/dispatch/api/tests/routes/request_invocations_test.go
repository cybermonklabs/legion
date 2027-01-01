//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestInvocationReadUnionsAllStoredStepsWithoutTruncating(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into request_invocations (login, invocation_id, generation, digest)
		values ('alice', 'many-steps', '40000000-0000-4000-8000-000000000001', $1)`, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `with keys as (
		insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, status)
		select 'alice', '/40000000-0000-4000-8000-000000000001/step-' || lpad(n::text, 3, '0'), 'digest', 'POST', '/test', null, 204
		from generate_series(1, 201) n returning login, idempotency_key
	)
	insert into request_invocation_steps (login, generation, step_key, physical_key)
	select login, '40000000-0000-4000-8000-000000000001', split_part(idempotency_key, '/', 3), idempotency_key from keys`); err != nil {
		t.Fatal(err)
	}
	var keys, states []string
	var statuses []*int
	for n := 1; n <= 201; n++ {
		keys = append(keys, fmt.Sprintf("step-%03d", n))
		states = append(states, "answered")
		statuses = append(statuses, new(204))
	}
	testserver.RequireInvocationRead(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/invocations/many-steps", nil, "alice"), "many-steps", new(strings.Repeat("a", 64)), keys, states, statuses)
	keys, states, statuses = append(keys, "unsent"), append(states, "none"), append(statuses, nil)
	testserver.RequireInvocationRead(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/invocations/many-steps?step_key=unsent&step_key=step-001&step_key=unsent", nil, "alice"), "many-steps", new(strings.Repeat("a", 64)), keys, states, statuses)
	for _, query := range []string{"?step_key=", "?step_key=bad/key", "?step_key=%22quoted%22", "?step_key=" + strings.Repeat("a", 129), "?unknown=step"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/invocations/many-steps"+query, nil, "alice"); response.Code != http.StatusBadRequest {
			t.Errorf("query %q: %d %s, want 400", query, response.Code, response.Body)
		}
	}
}

func TestInvocationStepRecoveryKeepsItsLogicalEchoAndRunsOnce(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "INVREC", "Invocation recovery")
	target := "/api/v2/issues/" + issue + "/comments"
	digest := strings.Repeat("A", 64)
	body := map[string]any{"body": "Only one recovered comment."}
	first := apitest.InvocationRequest(t, handler, http.MethodPost, target, body, "alice", "Recovery-ID", digest, `"note"`)
	if first.Code != http.StatusCreated || first.Header().Get("Idempotency-Key") != `"note"` {
		t.Fatalf("first: %d %s echo=%q", first.Code, first.Body, first.Header().Get("Idempotency-Key"))
	}
	var physical string
	if err := database.Pool.QueryRow(t.Context(), `select physical_key from request_invocation_steps where login = 'alice' and step_key = 'note'`).Scan(&physical); err != nil {
		t.Fatal(err)
	}
	apitest.LoseAnswer(t, database, physical)
	for _, key := range []string{"note", `"note"`} {
		again := apitest.InvocationRequest(t, handler, http.MethodPost, target, body, "alice", "Recovery-ID", digest, key)
		if again.Code != http.StatusCreated || !apitest.Replayed(again) || again.Header().Get("Idempotency-Key") != key {
			t.Fatalf("recovered step: %d %s echo=%q, want 201 replay with current %q", again.Code, again.Body, again.Header().Get("Idempotency-Key"), key)
		}
	}
	if apitest.CountRows(t, database, `select count(*) from comments where issue_key = $1`, issue) != 1 {
		t.Fatal("recovering an invocation comment posted it again")
	}
	for _, changed := range []struct{ id, digest string }{{"recovery-id", digest}, {"Recovery-ID", strings.ToLower(digest)}} {
		response := apitest.InvocationRequest(t, handler, http.MethodPost, target, body, "alice", changed.id, changed.digest, "another")
		if changed.id == "Recovery-ID" {
			if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusUnprocessableEntity || code != "KEY_REUSED" {
				t.Fatalf("digest case was normalized: %d %s", response.Code, response.Body)
			}
		} else if response.Code != http.StatusCreated || apitest.Replayed(response) {
			t.Fatalf("invocation id case was normalized: %d %s", response.Code, response.Body)
		}
	}
}

func TestInvocationMetadataOnlyWritesDoNotMarkAStepCommitted(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	mux := rig.V2Writes(func(w http.ResponseWriter, r *http.Request) {
		run := rig.Runs.Add(1)
		tx, err := rig.Database.Pool.Begin(r.Context())
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		defer tx.Rollback(r.Context())
		if _, err := tx.Exec(r.Context(), `update request_invocations set digest = digest where invocation_id = 'metadata-only'`); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if _, err := tx.Exec(r.Context(), `update request_invocation_steps set physical_key = physical_key where step_key = 'step'`); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if run == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		testserver.AnswerRun(run, w, r)
	})
	send := func() *httptest.ResponseRecorder {
		return apitest.InvocationRequest(t, mux, http.MethodPost, "/api/v2/test/a/writes", nil, "alice", "metadata-only", strings.Repeat("a", 64), "step")
	}
	if first := send(); first.Code != http.StatusInternalServerError {
		t.Fatalf("first attempt: %d %s, want 500", first.Code, first.Body)
	}
	if again := send(); again.Code != http.StatusCreated || apitest.Replayed(again) || rig.Runs.Load() != 2 {
		t.Fatalf("metadata-only failed attempt became committed: %d %s runs=%d", again.Code, again.Body, rig.Runs.Load())
	}
}

func TestInvocationFirstClaimWaitsForItsMetadataLock(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "INVLOCK", "Invocation row locking")
	callHandler, pid := testserver.OneConnectionHandler(t, deps)
	if _, err := database.Pool.Exec(t.Context(), `insert into request_invocations (login, invocation_id, generation, digest, created_at)
		values ('alice', 'locked-call', gen_random_uuid(), $1, now() - interval '25 hours')`, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `select 1 from request_invocations where login = 'alice' and invocation_id = 'locked-call' for update`); err != nil {
		t.Fatal(err)
	}
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answers <- apitest.InvocationRequest(t, callHandler, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "After row lock"}, "alice", "locked-call", strings.Repeat("b", 64), "note")
	}()
	if response, early := storetest.WaitForQueuedBehind(t, tx, pid, answers); early {
		t.Fatalf("rebind answered before its metadata row lock was released: %d %s", response.Code, response.Body)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "the expired invocation's locked rebind", answers)
	if response.Code != http.StatusCreated {
		t.Fatalf("rebind after lock release: %d %s", response.Code, response.Body)
	}
}

func TestAReportStepKeepsADecisionOfItsOwn(t *testing.T) {
	t.Parallel()
	const number = apitest.SettlementPull + 3
	f := testserver.NewReportObservationReplayFixture(t, number, false)
	repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, number)
	f.ObservePull(t, repositoryID, pullID+1)
	key, invocation := uuid.NewString(), "report-invocation-"+uuid.NewString()
	apitest.RequireRefused(t, f.Serve(f.Request(t, key)), http.StatusConflict, "RUN_REPORT_CONFLICT")
	f.CheckKeptRefusals(t, key, 1)

	f.ObservePull(t, repositoryID, pullID)
	step := func() *http.Request {
		request := f.Request(t, key)
		request.Header.Set(contracts.DispatchInvocationIDHeader, invocation)
		request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
		return request
	}
	first := apitest.WantStatus(t, "a step with the text of the refused plain key", f.Serve(step()), http.StatusOK)
	receipt := apitest.DecodeBody[report.Receipt](t, first)
	if apitest.Replayed(first) || receipt.Status != report.Accepted {
		t.Fatalf("the step answered %s with headers %v, want an acceptance of its own", first.Body, first.Header())
	}
	again := apitest.WantStatus(t, "repeat the step", f.Serve(step()), http.StatusOK)
	if !apitest.Replayed(again) || again.Header().Get(contracts.IdempotencyKeyHeader) != key ||
		apitest.DecodeBody[report.Receipt](t, again).ID != receipt.ID {
		t.Errorf("the repeated step answered %s with headers %v, want its receipt %s under its own key", again.Body, again.Header(), receipt.ID)
	}
	plain := f.Serve(f.Request(t, key))
	apitest.RequireRefused(t, plain, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if !apitest.Replayed(plain) {
		t.Errorf("the plain key lost its kept refusal: %v", plain.Header())
	}
}
