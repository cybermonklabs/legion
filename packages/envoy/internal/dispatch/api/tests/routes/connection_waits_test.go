//go:build testhooks

package routes_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var keyedWaits = connwait.Bounds{First: 200 * time.Millisecond, Later: 400 * time.Millisecond}

const pastBothWaits = time.Second

func boundedWritingRig(t *testing.T, options testserver.TestServerOptions, answer func(run int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite)) *testserver.KeyedRig {
	t.Helper()
	options.Store = storetest.WithConnectionWaits(t, storetest.Open(t), keyedWaits, 4)
	rig := testserver.NewWritingRigWith(t, options, answer)
	rig.Handler = accesslog.HandlerOn(apitest.KeyedRigPattern, rig.Handler, nil, slog.New(slog.DiscardHandler), nil)
	return rig
}

func TestAKeyedWriteRefusedAfterItsClaimCanBeSentAgainUnderItsKey(t *testing.T) {
	t.Parallel()
	const heldAfterTheAnswer = 12 * time.Second
	const key, path = "refused-after-its-claim", "/test/held/writes"
	for name, caller := range map[string]func(t *testing.T, options *testserver.TestServerOptions) func() *http.Request{
		"by a person": func(t *testing.T, _ *testserver.TestServerOptions) func() *http.Request {
			return func() *http.Request { return apitest.NewDispatchRequest(t, http.MethodPost, path, nil, "alice") }
		},
		"by an agent with a broker token": func(t *testing.T, options *testserver.TestServerOptions) func() *http.Request {
			broker, agent := ciphertokentest.NewStubBroker(t), testserver.NewBrokerCaller(t)
			options.BrokerTokens = apitest.StubBrokerTokens(t, broker)
			broker.Says("the-agents-token", apitest.PersonScopedTokenAnswer(agent.Jkt))
			return func() *http.Request { return agent.Presenting(t, http.MethodPost, path, "the-agents-token", nil) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var options testserver.TestServerOptions
			request := caller(t, &options)
			var rig *testserver.KeyedRig
			release := func() {}
			rig = boundedWritingRig(t, options, func(run int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
				if run == 1 {
					storetest.HoldConnections(t, rig.Database.Pool, 1)
					last, err := rig.Database.Pool.Acquire(testwait.Context(t))
					if err != nil {
						t.Errorf("hold the last connection: %v", err)
						return
					}
					release = func() { store.ReleaseAsNew(context.Background(), last) }
				}
				if err := write(r.Context(), nil); err != nil {
					api.ServerWriteHandlerErrorForTest(rig.Server, w, r, err)
					return
				}
				testserver.AnswerRun(run, w, r)
			})
			send := func() *httptest.ResponseRecorder {
				sent := request().WithContext(testwait.Context(t))
				sent.Header.Set("Idempotency-Key", key)
				response := httptest.NewRecorder()
				rig.Handler.ServeHTTP(response, sent)
				return response
			}
			apitest.RequireTryAgain(t, "the write whose wait after its claim was refused", send().Result(), apicode.DatabaseBusy)
			testwait.Span(t, heldAfterTheAnswer, "the pool stays held for longer than a request takes to free its key")
			release()
			again := send()
			if again.Code != http.StatusCreated {
				t.Errorf("the write sent again once one connection was free: status=%d body=%s, want 201", again.Code, again.Body.String())
			}
			if writes := rig.Writes(t); !slices.Equal(writes, []int32{2}) {
				t.Errorf("the runs that wrote are %v, want the second alone", writes)
			}
		})
	}
}

func TestAKeyKeepsNoAnswerOfAWriteThatPassedOverItsRefusedWait(t *testing.T) {
	t.Parallel()
	var rig *testserver.KeyedRig
	waits := make(chan *connwait.RefusedWait, 1)
	rig = testserver.NewKeyedRigWith(t, testserver.TestServerOptions{}, apitest.KeyedRigPattern, func(run int32, w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if run == 1 {
			refusing, refused := connwait.RefuseWait(ctx, 1)
			ctx = refusing
			waits <- refused
		}
		if _, err := rig.Database.Pool.Exec(ctx, `select 1`); err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		testserver.AnswerRun(run, w, r)
	})
	rig.Handler = accesslog.HandlerOn(apitest.KeyedRigPattern, rig.Handler, nil, slog.New(slog.DiscardHandler), nil)
	const key = "passes-over-its-refused-wait"
	first := rig.Send(t, "a", nil, "alice", key)
	if !testwait.Receive(t, "the refused wait", waits).Reached() {
		t.Fatal("the write waited for no connection")
	}
	apitest.RequireTryAgain(t, "the write that answered something else after its refused wait", first.Result(), apicode.DatabaseBusy)
	again := testwait.Until(t, "the key of the refused write to be free", func() (*httptest.ResponseRecorder, bool) {
		sent := rig.Send(t, "a", nil, "alice", key)
		return sent, sent.Code != http.StatusConflict
	})
	if again.Code != http.StatusCreated {
		t.Errorf("the write sent again under its key: status=%d body=%s, want 201", again.Code, again.Body)
	}
}

func TestARequestThatHasCommittedAnswersItsResultHoweverLongItWaits(t *testing.T) {
	t.Parallel()
	for name, commit := range map[string]func(ctx context.Context, rig *testserver.KeyedRig, run int32, write testserver.RigWrite) error{
		"after a transaction": func(ctx context.Context, _ *testserver.KeyedRig, _ int32, write testserver.RigWrite) error {
			return write(ctx, nil)
		},
		"after one statement that writes and answers": func(ctx context.Context, rig *testserver.KeyedRig, run int32, _ testserver.RigWrite) error {
			var wrote int32
			return rig.Database.Pool.QueryRow(ctx, `insert into keyed_rig_writes (run) values ($1) returning run`, run).Scan(&wrote)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var rig *testserver.KeyedRig
			var held sync.WaitGroup
			rig = boundedWritingRig(t, testserver.TestServerOptions{}, func(run int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
				if err := commit(r.Context(), rig, run, write); err != nil {
					api.ServerWriteHandlerErrorForTest(rig.Server, w, r, err)
					return
				}
				release := storetest.HoldConnections(t, rig.Database.Pool, 0)
				held.Go(func() {
					time.Sleep(pastBothWaits)
					release()
				})
				var wrote int
				if err := rig.Database.Pool.QueryRow(r.Context(), `select count(*) from keyed_rig_writes`).Scan(&wrote); err != nil {
					api.ServerWriteHandlerErrorForTest(rig.Server, w, r, err)
					return
				}
				core.WriteJSON(w, http.StatusCreated, map[string]int{"wrote": wrote})
			})
			key := "committed-then-waited"
			for _, sent := range []string{"the write", "the write sent again under its key"} {
				if response := rig.Send(t, "committed", nil, "alice", key); response.Code != http.StatusCreated || apitest.DecodeBody[map[string]int](t, response)["wrote"] != 1 {
					t.Errorf("%s: status=%d body=%s, want 201 with one write", sent, response.Code, response.Body.String())
				}
			}
			testwait.Returns(t, "the pool to be free", held.Wait)
			if writes := rig.Writes(t); !slices.Equal(writes, []int32{1}) {
				t.Errorf("the runs that wrote are %v, want the first alone", writes)
			}
		})
	}
}

func TestAReadThatWaitsLongerThanAFirstWaitIsAnsweredAfterAStatement(t *testing.T) {
	t.Parallel()
	bounds := connwait.Bounds{First: 200 * time.Millisecond, Later: time.Hour}
	database := storetest.WithConnectionWaits(t, storetest.Open(t), bounds, 4)
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database})
	handler := accesslog.HandlerOn("/reads", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var one int
		if err := database.Pool.QueryRow(r.Context(), `select 1`).Scan(&one); err != nil {
			api.ServerWriteHandlerErrorForTest(served, w, r, err)
			return
		}
		release := storetest.HoldConnections(t, database.Pool, 0)
		time.AfterFunc(2*bounds.First, release)
		if err := database.Pool.QueryRow(r.Context(), `select 1`).Scan(&one); err != nil {
			api.ServerWriteHandlerErrorForTest(served, w, r, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, one)
	}), nil, slog.New(slog.DiscardHandler), nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/reads", nil))
	if response.Code != http.StatusOK {
		t.Errorf("a read that waited %s after a statement: status=%d body=%s, want 200", 2*bounds.First, response.Code, response.Body.String())
	}
}
