//go:build testhooks

package requests_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func invocationWrites(t *testing.T, rig *testserver.KeyedRig) func(ctx context.Context, run int32) error {
	t.Helper()
	if _, err := rig.Database.Pool.Exec(t.Context(), `create table invocation_late_writes (run integer not null)`); err != nil {
		t.Fatal(err)
	}
	return func(ctx context.Context, run int32) error {
		tx, err := rig.Database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `insert into invocation_late_writes values ($1)`, run); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
}

func TestInvocationExpiryKeepsALateHolderAndItsPhysicalKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	(*api.ServerRequestKeyRenewalForTest(rig.Server)) = apitest.PastTheRun
	commit := invocationWrites(t, rig)
	release, releaseOnce := apitest.HeldUntilReleased(t)
	holding := make(chan struct{}, 1)
	mux := rig.V2Writes(func(w http.ResponseWriter, r *http.Request) {
		run := rig.Runs.Add(1)
		if r.PathValue("thing") == "late" {
			holding <- struct{}{}
			<-release
		}
		if err := commit(r.Context(), run); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		testserver.AnswerRun(run, w, r)
	})
	send := func(thing, step, digest string) *httptest.ResponseRecorder {
		return apitest.InvocationRequest(t, mux, http.MethodPost, "/api/v2/test/"+thing+"/writes", nil, "alice", "late-call", digest, step)
	}
	digest := strings.Repeat("a", 64)
	if first := send("early", "early", digest); first.Code != http.StatusCreated {
		t.Fatalf("first step: %d %s", first.Code, first.Body)
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `update request_invocations set created_at = now() - interval '23 hours' where invocation_id = 'late-call'`); err != nil {
		t.Fatal(err)
	}
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- send("late", "late", digest) }()
	testwait.Receive(t, "the late invocation step's admitted holder", holding)
	var oldPhysical string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select physical_key from request_invocation_steps where login = 'alice' and step_key = 'late'`).Scan(&oldPhysical); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `update request_invocations set created_at = now() - interval '25 hours' where invocation_id = 'late-call'`); err != nil {
		t.Fatal(err)
	}
	if err := platform.SweepRequestKeysForTest(t.Context(), rig.Database.Pool); err != nil {
		t.Fatal(err)
	}
	if apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, oldPhysical) != 1 {
		t.Fatal("ordinary old-build key sweep removed a late admitted physical key")
	}
	if response := send("new", "late", strings.Repeat("b", 64)); response.Code != http.StatusCreated || apitest.Replayed(response) {
		t.Fatalf("rebinding the expired id: %d %s, want a fresh generation", response.Code, response.Body)
	}
	releaseOnce()
	if response := apitest.AwaitResponse(t, answer); response.Code != http.StatusCreated {
		t.Fatalf("old admitted holder could not finish after rebind: %d %s", response.Code, response.Body)
	}
	if apitest.CountRows(t, rig.Database, `select count(*) from invocation_late_writes`) != 3 {
		t.Fatal("the early, late and rebound generation did not each commit once")
	}
	if apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1 and status = 201 and committed_at is not null`, oldPhysical) != 1 {
		t.Fatal("old holder did not settle its own physical key")
	}
}

func TestALateStepsRefusalListsNoStepOfALaterInvocation(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	(*api.ServerRequestKeyRenewalForTest(rig.Server)) = apitest.PastTheRun
	commit := invocationWrites(t, rig)
	release, releaseOnce := apitest.HeldUntilReleased(t)
	holding := make(chan struct{}, 2)
	mux := rig.V2Writes(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("thing") != "refused" {
			run := rig.Runs.Add(1)
			if err := commit(r.Context(), run); err != nil {
				t.Error(err)
			}
			testserver.AnswerRun(run, w, r)
			return
		}
		holding <- struct{}{}
		<-release
		core.WriteErrorForTest(w, r, apicode.InvalidQuery, "the step is refused")
	})
	request := func(thing, step string, body io.Reader) *http.Request {
		request := httptest.NewRequest(http.MethodPost, "/api/v2/test/"+thing+"/writes", body)
		request.Header.Set("X-Dispatch-User", "alice")
		request.Header.Set("Dispatch-Invocation-Id", "reused-call")
		request.Header.Set("Dispatch-Invocation-Digest", strings.Repeat("a", 64))
		request.Header.Set(contracts.IdempotencyKeyHeader, step)
		return request
	}
	serve := func(request *http.Request) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		return response
	}
	send := func(thing, step string) *httptest.ResponseRecorder { return serve(request(thing, step, nil)) }
	requireSteps := func(what string, response *httptest.ResponseRecorder, status int, want string) {
		t.Helper()
		if steps := string(apitest.DecodeBody[map[string]json.RawMessage](t, response)["invocation_steps"]); response.Code != status || steps != want {
			t.Errorf("%s: %d %s, want %d with the steps %s", what, response.Code, response.Body, status, want)
		}
	}
	apitest.RequireTaken(t, "the first invocation's step", send("taken", "first"), http.StatusCreated)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- send("refused", "late") }()
	testwait.Receive(t, "the first invocation's late step", holding)
	body, arriving := io.Pipe()
	testcleanup.Add(t, func() { arriving.CloseWithError(io.ErrUnexpectedEOF) })
	repeated := make(chan *httptest.ResponseRecorder, 1)
	repeat := request("refused", "late", body)
	go func() { repeated <- serve(repeat) }()
	if _, err := arriving.Write(nil); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `update request_invocations set created_at = now() - interval '25 hours' where invocation_id = 'reused-call'`); err != nil {
		t.Fatal(err)
	}
	apitest.RequireTaken(t, "the later invocation's step", send("taken", "second"), http.StatusCreated)
	if err := arriving.Close(); err != nil {
		t.Fatal(err)
	}
	requireSteps("the late step's repeat", apitest.AwaitResponse(t, repeated), http.StatusConflict, `[]`)
	releaseOnce()
	requireSteps("the late step", apitest.AwaitResponse(t, answer), http.StatusBadRequest, `[]`)
	requireSteps("a step of the later invocation", send("refused", "third"), http.StatusBadRequest, `[{"key":"second","state":"answered","status":201}]`)
}

func TestInvocationExpiryLeavesItsOwedDeliveryRecoverable(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.AgentSessions)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	author, err := json.Marshal(model.Actor{Kind: "user", ID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	var message string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into comments (direct_session_id, author, body, moved) values ('s1', $1, 'Owed invocation send', true) returning id::text
	`, author).Scan(&message); err != nil {
		t.Fatal(err)
	}
	apitest.CommitKeyedDelivery(t, database, message, "steer")
	if _, err := database.Pool.Exec(t.Context(), `with released as (
		update delivery_intents set claimed_at = null where post_id = $1 returning post_id
	)
	update comment_deliveries set claimed_at = null from released where comment_id = released.post_id`, message); err != nil {
		t.Fatalf("release the dead sender's claim: %v", err)
	}
	var generation string
	if err := database.Pool.QueryRow(t.Context(), `insert into request_invocations (login, invocation_id, generation, digest, created_at)
		values ('alice', 'owed-call', gen_random_uuid(), $1, now() - interval '25 hours') returning generation::text`, strings.Repeat("a", 64)).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	physical := "/" + generation + "/send"
	if _, err := database.Pool.Exec(t.Context(), `insert into request_keys (login, idempotency_key, request_digest, method, path, leased_at, recovery, committed_at)
		values ('alice', $1, 'digest', 'POST', '/api/v1/agents/s1/messages', null, jsonb_build_object('message_id', $2::text, 'delivery', 'steer'), now())`, physical, message); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `insert into request_invocation_steps (login, generation, step_key, physical_key) values ('alice', $1::uuid, 'send', $2)`, generation, physical); err != nil {
		t.Fatal(err)
	}
	usecases.MaintenancePassForTest(t.Context(), database.Pool)
	if err := api.ServerSettleOwedDeliveriesForTest(served, t.Context()); err != nil {
		t.Fatal(err)
	}
	testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, EnvoyURL: listener.URL, Relay: true})
	testwait.Until(t, "the old invocation's owed delivery (listener keys)", func() ([]string, bool) {
		keys := apitest.KeysOf(sends)
		return keys, len(keys) == 1
	})
	if keys := apitest.KeysOf(sends); !slices.Equal(keys, []string{message + ":steer"}) {
		t.Fatalf("owed delivery sent %v, want one send of %s", keys, message)
	}
	if apitest.CountRows(t, database, `select count(*) from request_keys where idempotency_key = $1 and recovery ->> 'message_id' = $2`, physical, message) != 1 {
		t.Fatal("metadata expiry removed a physically fresh recovery point")
	}
	testserver.RequireInvocationRead(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/invocations/owed-call?step_key=send", nil, "alice"), "owed-call", nil, []string{"send"}, []string{"none"}, []*int{nil})
	if apitest.CountRows(t, database, `select count(*) from request_invocations where invocation_id = 'owed-call'`) != 0 {
		t.Fatal("maintenance did not remove the expired invocation metadata")
	}
}

func TestTheInvocationSweepLeavesAnInvocationThatARerunHolds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), apitest.SeedExpiredInvocationSteps, 4); err != nil {
		t.Fatal(err)
	}
	rerun, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer rerun.Rollback(context.Background())
	if _, err := rerun.Exec(t.Context(), `select from request_invocations where login = 'alice' and invocation_id = 'call-1' for update`); err != nil {
		t.Fatal(err)
	}
	const left = `select count(*) from request_invocations i join request_invocation_steps s using (login, generation) where i.invocation_id = $1`
	if err := platform.SweepRequestInvocationsForTest(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	if held, free := apitest.CountRows(t, database, left, "call-1"), apitest.CountRows(t, database, left, "call-2"); held != 2 || free != 0 {
		t.Fatalf("steps left while a rerun holds call-1: call-1 %d, call-2 %d; want 2 and 0", held, free)
	}
	if err := rerun.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := platform.SweepRequestInvocationsForTest(t.Context(), database.Pool); err != nil {
		t.Fatal(err)
	}
	if rows := apitest.CountRows(t, database, `select count(*) from request_invocations`); rows != 0 {
		t.Fatalf("invocations left once the rerun let go: %d, want 0", rows)
	}
}

func TestARefusalThatCannotReadItsInvocationsStepsSaysTryAgain(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	steps := rig.V2Answers(func(core.ApiRouteForTest) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			apirefusal.Write(w, r, apirefusal.V2Problem, apicode.InvalidQuery, "an unknown query key")
		}
	})
	for nth := 1; ; nth++ {
		var refused *connwait.RefusedWait
		served := accesslog.HandlerOn("/steps", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, wait := connwait.RefuseWait(r.Context(), nth)
			refused = wait
			steps.ServeHTTP(w, r.WithContext(ctx))
		}), nil, slog.New(slog.DiscardHandler), nil)
		response := apitest.InvocationRequest(t, served, http.MethodPost, "/api/v2/test/thing/writes", nil, "alice", "refused-steps", strings.Repeat("a", 64), "step")
		if !refused.Reached() {
			if response.Code != http.StatusBadRequest || nth == 1 {
				t.Fatalf("%d waits, then status %d body %s; want a wait for the steps, and the refusal of the query without one", nth-1, response.Code, response.Body)
			}
			return
		}
		apitest.RequireTryAgain(t, fmt.Sprintf("wait %d refused", nth), response.Result(), apitest.TryAgainCode(nth))
	}
}
