//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestALockOnlyTransactionMarksNothing(t *testing.T) {
	t.Parallel()
	var rig *testserver.KeyedRig
	rig = testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		tx, err := rig.Database.Pool.Begin(r.Context())
		if err != nil {
			t.Errorf("begin: %v", err)
			return
		}
		defer tx.Rollback(r.Context())
		if _, err := tx.Exec(r.Context(), `select n from keyed_rig_locked for update`); err != nil {
			t.Errorf("lock: %v", err)
		}
		if err := tx.Commit(r.Context()); err != nil {
			t.Errorf("commit the lock: %v", err)
		}
		if run == 1 {
			core.WriteJSON(w, http.StatusInternalServerError, core.ErrorBodyForTest{Code: "AFTER_THE_LOCK", Error: "failed after the lock"})
			return
		}
		testserver.AnswerRun(run, w, r)
	})
	if _, err := rig.Database.Pool.Exec(context.Background(),
		`create table keyed_rig_locked (n integer); insert into keyed_rig_locked values (0)`); err != nil {
		t.Fatal(err)
	}
	if first := rig.Send(t, "a", nil, "alice", "locked"); first.Code != http.StatusInternalServerError {
		t.Fatalf("first: status=%d body=%s", first.Code, first.Body.String())
	}
	if again := rig.Send(t, "a", nil, "alice", "locked"); again.Code != http.StatusCreated || apitest.Replayed(again) || rig.Runs.Load() != 2 {
		t.Fatalf("the next attempt after a lock-only commit: status=%d body=%s runs=%d, want the request run again",
			again.Code, again.Body.String(), rig.Runs.Load())
	}
}

func TestACommitThatFailsAfterTheMarkLeavesNoMark(t *testing.T) {
	t.Parallel()
	var rig *testserver.KeyedRig
	rig = testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		tx, err := rig.Database.Pool.Begin(r.Context())
		if err != nil {
			t.Errorf("begin: %v", err)
			return
		}
		defer tx.Rollback(r.Context())
		values := []int32{run}
		if run == 1 {
			values = []int32{7, 7}
		}
		for _, value := range values {
			if _, err := tx.Exec(r.Context(), `insert into keyed_rig_deferred (n) values ($1)`, value); err != nil {
				t.Errorf("insert %d: %v", value, err)
			}
		}
		if err := tx.Commit(r.Context()); err != nil {
			core.WriteJSON(w, http.StatusInternalServerError, core.ErrorBodyForTest{Code: "COMMIT_FAILED", Error: err.Error()})
			return
		}
		testserver.AnswerRun(run, w, r)
	})
	if _, err := rig.Database.Pool.Exec(context.Background(),
		`create table keyed_rig_deferred (n integer unique deferrable initially deferred)`); err != nil {
		t.Fatal(err)
	}
	first := rig.Send(t, "a", nil, "alice", "deferred")
	if first.Code != http.StatusInternalServerError || !strings.Contains(first.Body.String(), "COMMIT_FAILED") {
		t.Fatalf("first: status=%d body=%s, want the COMMIT refused", first.Code, first.Body.String())
	}
	if rows := rig.Rows(t); rows != 0 {
		t.Fatalf("request_keys holds %d rows after a refused COMMIT, want the key released: its mark rolled back with the write", rows)
	}
	again := rig.Send(t, "a", nil, "alice", "deferred")
	if again.Code != http.StatusCreated || apitest.Replayed(again) || rig.Runs.Load() != 2 {
		t.Fatalf("the next attempt: status=%d body=%s runs=%d, want the request run again", again.Code, again.Body.String(), rig.Runs.Load())
	}
	var stored int
	if err := rig.Database.Pool.QueryRow(context.Background(), `select count(*) from keyed_rig_deferred`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 1 {
		t.Fatalf("keyed_rig_deferred holds %d rows, want the second run's one", stored)
	}
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestTheMaintenanceLoopKeepsAKeyForItsWholeWindow(t *testing.T) {
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	for _, key := range []string{"inside", "past"} {
		if response := rig.Send(t, "a", nil, "alice", key); response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d", key, response.Code)
		}
	}
	if _, err := rig.Database.Pool.Exec(context.Background(), `
		update request_keys set created_at = now() - case idempotency_key
			when 'inside' then interval '23 hours' else interval '25 hours' end
	`); err != nil {
		t.Fatal(err)
	}
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	fake := clocktest.New(time.Now())
	first := fake.Now().Add(api.MaintenanceSweepInterval)
	leases := apitest.SweepLeases(t, rig.Database)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		api.RunMaintenanceSweepOnForTest(ctx, fake, rig.Database.Pool, api.MaintenanceSweepInterval, leases)
	}()
	fake.AwaitArmedAt(t, "the maintenance loop's first tick", first)
	fake.Set(first)
	testwait.Until(t, "the maintenance loop's first leased pass (the lease lines it logged)", func() (string, bool) {
		return logs.Lines("lease="), countLeaseLines(logs, "dispatch duty: leased pass ran", api.MaintenanceLeaseForTest) > 0
	})
	stop()
	testwait.Receive(t, "the maintenance loop to return once stopped", done)
	var keys []string
	rows, err := rig.Database.Pool.Query(context.Background(), `select idempotency_key from request_keys order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	if !apitest.EqualStrings(keys, []string{"inside"}) {
		t.Fatalf("after the loop's pass the keys are %v, want the 23-hour-old one kept and the 25-hour-old one gone", keys)
	}
	if inside := rig.Send(t, "a", nil, "alice", "inside"); !apitest.Replayed(inside) {
		t.Fatalf("a repeat of the 23-hour-old press: status=%d body=%s, want it replayed", inside.Code, inside.Body.String())
	}
}

func TestAReplayCarriesTheFirstAnswersHeaders(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "/test/a/writes/1")
		testserver.AnswerRun(run, w, r)
	})
	// The connection age limit (maxConnAgeHandler) on a connection past its age.
	aged := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		rig.Handler.ServeHTTP(w, r)
	})
	first := apitest.KeyedRequest(t, aged, http.MethodPost, "/test/a/writes", nil, "alice", "located")
	again := rig.Send(t, "a", nil, "alice", "located")
	for name, response := range map[string]*httptest.ResponseRecorder{"first": first, "the replay": again} {
		if response.Header().Get("Location") != "/test/a/writes/1" || !strings.HasPrefix(response.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("%s: headers %v, want the handler's Location and Content-Type", name, response.Header())
		}
	}
	if !apitest.Replayed(again) || again.Header().Get(contracts.IdempotencyKeyHeader) != "located" {
		t.Fatalf("the replay: headers %v, want it replayed under its key", again.Header())
	}
	if sent := first.Result().Header.Get("Connection"); sent != "close" {
		t.Fatalf("first: Connection %q, want the close its connection's age set", sent)
	}
	var stored http.Header
	if err := rig.Database.Pool.QueryRow(context.Background(),
		`select headers from request_keys where login = 'alice' and idempotency_key = 'located'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if values, kept := stored["Connection"]; kept || stored.Get("Location") != "/test/a/writes/1" {
		t.Errorf("the stored headers = %v, want the Location and no Connection (kept %q)", stored, values)
	}
	if values, sent := again.Result().Header["Connection"]; sent {
		t.Errorf("the replay sent Connection %q, the first answer's connection's", values)
	}
	if repeat := apitest.KeyedRequest(t, aged, http.MethodPost, "/test/a/writes", nil, "alice", "located"); !apitest.Replayed(repeat) || repeat.Result().Header.Get("Connection") != "close" {
		t.Errorf("a replay on a connection past its age: headers %v, want it replayed with its own Connection: close", repeat.Result().Header)
	}

	t.Run("a row that holds the connection headers", func(t *testing.T) {
		if _, err := rig.Database.Pool.Exec(context.Background(), `
			update request_keys set headers = headers || $1::jsonb
			where login = 'alice' and idempotency_key = 'located'
		`, http.Header{
			"Connection": {"close, X-Hop"}, "X-Hop": {"1"}, "Keep-Alive": {"timeout=5"},
			"Proxy-Authenticate": {"stand-in"}, "Proxy-Authorization": {"stand-in"}, "Proxy-Connection": {"keep-alive"},
			"Te": {"trailers"}, "Trailer": {"X-Trail"}, "Transfer-Encoding": {"chunked"}, "Upgrade": {"websocket"},
		}); err != nil {
			t.Fatalf("store the connection headers in the row: %v", err)
		}
		held := rig.Send(t, "a", nil, "alice", "located")
		if got, want := held.Result().Header, again.Result().Header; !apitest.Replayed(held) || !maps.EqualFunc(got, want, slices.Equal[[]string]) {
			t.Fatalf("the replay sent %v, want %v, as before the row held them", got, want)
		}
	})

	t.Run("a row with mixed-case connection headers", func(t *testing.T) {
		if _, err := rig.Database.Pool.Exec(t.Context(), `
			update request_keys set headers = $1::jsonb
			where login = 'alice' and idempotency_key = 'located'
		`, http.Header{
			"connection": {"close, X-Foo"}, "CoNnEcTiOn": {"x-bar"},
			"x-FOO": {"1"}, "X-bAR": {"2"}, "keep-alive": {"timeout=5"}, "TE": {"trailers"},
			"Content-Type": {"application/json"}, "location": {"/test/a/writes/1"},
			"Idempotency-Key": {"located"},
		}); err != nil {
			t.Fatal(err)
		}
		held := rig.Send(t, "a", nil, "alice", "located")
		if got, want := held.Result().Header, again.Result().Header; !apitest.Replayed(held) || !maps.EqualFunc(got, want, slices.Equal[[]string]) {
			t.Fatalf("the replay sent %v, want %v; field names are case-insensitive", got, want)
		}
	})
	t.Run("receiver identity is not replayed", func(t *testing.T) {
		process := "first-process"
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(docs.ProcessHeader, process)
			rig.Handler.ServeHTTP(w, r)
		})
		first := apitest.KeyedRequest(t, handler, http.MethodPost, "/test/a/writes", nil, "alice", "receiver")
		process = "second-process"
		again := apitest.KeyedRequest(t, handler, http.MethodPost, "/test/a/writes", nil, "alice", "receiver")
		if !apitest.Replayed(again) || again.Body.String() != first.Body.String() || again.Header().Get(docs.ProcessHeader) != "second-process" {
			t.Fatalf("replayed answer changed its body or named a stale receiver: status %d, headers %v, body %s", again.Code, again.Header(), again.Body.String())
		}
		var stored http.Header
		if err := rig.Database.Pool.QueryRow(t.Context(),
			`select headers from request_keys where login = 'alice' and idempotency_key = 'receiver'`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if stored.Get(docs.ProcessHeader) != "" {
			t.Errorf("request-key storage retained the original receiving process: %v", stored)
		}
		if _, err := rig.Database.Pool.Exec(t.Context(), `update request_keys set headers = headers || $1::jsonb
			where login = 'alice' and idempotency_key = 'receiver'`, http.Header{docs.ProcessHeader: {"stale-stored-process"}}); err != nil {
			t.Fatal(err)
		}
		old := apitest.KeyedRequest(t, handler, http.MethodPost, "/test/a/writes", nil, "alice", "receiver")
		if !apitest.Replayed(old) || old.Header().Get(docs.ProcessHeader) != "second-process" || old.Body.String() != first.Body.String() {
			t.Fatalf("an older stored answer replaced its current receiver identity: headers %v, body %s", old.Header(), old.Body.String())
		}
	})
}

func TestAKeyedWriteOmitsMixedCaseConnectionFieldsFromStorage(t *testing.T) {
	t.Parallel()
	metadata := []string{"original", "unused capacity"}
	wire := http.Header{
		"Connection": {"x-first"}, "coNNection": {"close, X-Second"},
		"x-fIRst": {"one"}, "X-SECOND": {"two"}, "TE": {"trailers"},
		"X-Meta": metadata[:1], "x-mEta": {"alias"},
	}
	rig := testserver.NewKeyedRig(t, func(run int32, w http.ResponseWriter, r *http.Request) {
		maps.Copy(w.Header(), wire)
		testserver.AnswerRun(run, w, r)
	})
	const key = "mixed-live"
	first := rig.Send(t, "a", nil, "alice", key)
	for name, values := range wire {
		if got := first.Result().Header[name]; !slices.Equal(got, values) {
			t.Errorf("the first answer's %q = %q, want %q", name, got, values)
		}
	}
	if metadata[1] != "unused capacity" {
		t.Fatal("filtering the stored copy wrote into the first answer's header values")
	}
	var stored http.Header
	if err := rig.Database.Pool.QueryRow(t.Context(),
		`select headers from request_keys where login = 'alice' and idempotency_key = $1`, key).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	for name := range stored {
		switch http.CanonicalHeaderKey(name) {
		case "Connection", "Te", "X-First", "X-Second":
			t.Errorf("the stored answer kept connection field %q", name)
		}
	}
	if want := []string{"original", "alias"}; !slices.Equal(stored.Values("X-Meta"), want) {
		t.Errorf("the stored metadata = %q, want %q", stored.Values("X-Meta"), want)
	}
}

// If this test fails because it is brittle, delete it.
func TestARecoveredReplayKeepsNothingOfARefusal(t *testing.T) {
	t.Parallel()
	stored := []byte(`{"code":"MESSAGE_TARGET_CHANGED","error":"the target moved","advice":{"kept":true}}`)
	refused := http.StatusConflict
	held := *core.NewHeldRequestKeyForTest(core.HeldRequestKeyFieldsForTest{Status: &refused, Response: stored, Kept: true})
	if body := core.HeldRequestKeyStoredSuccessForTest(held); body != nil {
		t.Fatalf("a refusal's stored body = %s, want none handed to the replay", body)
	}
	created := http.StatusCreated
	(*core.HeldRequestKeyStatusForTest(&held)) = &created
	if body := core.HeldRequestKeyStoredSuccessForTest(held); string(body) != string(stored) {
		t.Fatalf("a success's stored body = %s, want it handed to the replay", body)
	}
	response := httptest.NewRecorder()
	api.ServerWriteRefreshedForTest((&api.ServerForTest{Server: &core.Server{}}), response, nil, http.StatusCreated, stored, map[string]any{"id": "m1"})
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if _, merged := answer["code"]; merged || string(answer["advice"]) != `{"kept":true}` || string(answer["id"]) != `"m1"` {
		t.Fatalf("the refreshed answer = %s, want the resource and the first answer's advice alone", response.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestARecoveredReplayKeepsAnUnknownAudience(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	for _, known := range []bool{false, true} {
		stored, err := json.Marshal(map[string]any{"id": "m1", "write_recipients": model.WriteRecipients{
			Known: known, Items: []model.WriteRecipient{}, EventIDs: []int64{},
		}})
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/api/v1/messages", nil)
		api.ServerWriteRefreshedForTest(served, response, request, http.StatusCreated, stored, map[string]any{"id": "m1"})
		var answer core.WriteRecipientFieldsForTest
		if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if answer.Recipients == nil || answer.Recipients.Known != known {
			t.Errorf("the replay of a first answer whose audience was known=%v answered %s, want known=%v", known, response.Body.String(), known)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestARequestKeysRowIsOneOfItsStates(t *testing.T) {
	t.Parallel()
	rig := testserver.NewKeyedRig(t, testserver.AnswerRun)
	for name, statement := range map[string]string{
		"an answer under a lease": `insert into request_keys (login, idempotency_key, request_digest, method, path, status)
			values ('alice', 'a', 'd', 'POST', '/p', 201)`,
		"a body with no status": `insert into request_keys (login, idempotency_key, request_digest, method, path, response)
			values ('alice', 'b', 'd', 'POST', '/p', ''::bytea)`,
		"attempt zero": `insert into request_keys (login, idempotency_key, request_digest, method, path, attempt)
			values ('alice', 'c', 'd', 'POST', '/p', 0)`,
	} {
		if _, err := rig.Database.Pool.Exec(context.Background(), statement); err == nil {
			t.Errorf("%s: stored, want the row refused", name)
		}
	}
}
