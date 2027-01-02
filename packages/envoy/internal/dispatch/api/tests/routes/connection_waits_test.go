//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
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
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var keyedWaits = connwait.Bounds{First: 200 * time.Millisecond, Later: 400 * time.Millisecond}

const pastBothWaits = time.Second

func boundedWritingRig(t *testing.T, options testserver.TestServerOptions, answer func(run int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite)) *testserver.KeyedRig {
	t.Helper()
	options.Store = storetest.WithConnectionWaits(t, storetest.Open(t), keyedWaits)
	rig := testserver.NewWritingRigWith(t, options, answer)
	rig.Handler = accesslog.HandlerOn(apitest.KeyedRigPattern, rig.Handler, nil, slog.New(slog.DiscardHandler), nil)
	return rig
}

func TestAKeyedWriteRefusedAfterItsClaimCanBeSentAgainUnderItsKey(t *testing.T) {
	t.Parallel()
	const longerThanARequestFreesItsKey = core.KeyedBookkeeping + time.Second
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
			limits := clocktest.New(time.Now())
			options := testserver.TestServerOptions{Clock: limits}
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
			testwait.Span(t, keyedWaits.Later/2, "the release of the key begins to wait for its connection")
			limits.Advance(longerThanARequestFreesItsKey)
			release()
			apitest.AwaitFreedKeys(t, rig.Database, "the key of the refused write to be free")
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

func TestARefusalGoesOutBeforeItsKeyIsFreedThoughTheServerStops(t *testing.T) {
	t.Parallel()
	for name, stops := range map[string]bool{"while the server serves": false, "once the server admits no more work": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var rig *testserver.KeyedRig
			var release func()
			rig = boundedWritingRig(t, testserver.TestServerOptions{}, func(_ int32, w http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
				release = storetest.HoldConnections(t, rig.Database.Pool, 0)
				if stops {
					rig.Server.Detached.Stop()
				}
				api.ServerWriteHandlerErrorForTest(rig.Server, w, r, write(r.Context(), nil))
			})
			served := httptest.NewServer(rig.Handler)
			testcleanup.Add(t, served.Close)
			sent := apitest.NewDispatchRequest(t, http.MethodPost, served.URL+"/test/held/writes", nil, "alice").WithContext(testwait.Context(t))
			sent.RequestURI = ""
			sent.Header.Set("Idempotency-Key", "refused-while-it-stops")
			response, err := http.DefaultClient.Do(sent)
			if err != nil {
				t.Fatalf("the refused write got no answer while the release of its key waits for a connection: %v", err)
			}
			apitest.RequireTryAgain(t, "the refused write", response, apicode.DatabaseBusy)
			release()
			apitest.AwaitFreedKeys(t, rig.Database, "the key of the refused write to be free")
		})
	}
}

func TestAWriteThatPanicsAfterARefusedWaitFreesItsKeyOnceAConnectionIsFree(t *testing.T) {
	t.Parallel()
	const failure = "the handler's own failure"
	var rig *testserver.KeyedRig
	var release func()
	rig = boundedWritingRig(t, testserver.TestServerOptions{}, func(_ int32, _ http.ResponseWriter, r *http.Request, write testserver.RigWrite) {
		release = storetest.HoldConnections(t, rig.Database.Pool, 0)
		if _, refused := connwait.Refused(write(r.Context(), nil)); !refused {
			t.Error("the write got a connection of a full pool")
		}
		panic(failure)
	})
	func() {
		defer func() {
			if recovered := recover(); recovered != failure {
				t.Fatalf("recovered %v, want the handler's panic", recovered)
			}
		}()
		rig.Send(t, "a", nil, "alice", "panics-after-a-refused-wait")
	}()
	release()
	apitest.AwaitFreedKeys(t, rig.Database, "the key of the write that panicked to be free")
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
	apitest.AwaitFreedKeys(t, rig.Database, "the key of the refused write to be free")
	again := rig.Send(t, "a", nil, "alice", key)
	if again.Code != http.StatusCreated {
		t.Errorf("the write sent again under its key: status=%d body=%s, want 201", again.Code, again.Body)
	}
}

func TestAWriteThatConflictsAnswersARefusedWaitAndLogsNoOtherError(t *testing.T) {
	logged := apitest.CaptureLog(t)
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	path := "/api/v1/issues/" + testserver.CreateTestIssue(t, handler, "FULL", "An issue that no attempt changes") + "/status-change"
	apitest.ArmConflict(t, handler, http.MethodPost, path, "every", store.BeforeFirstWrite, "")
	apitest.RequireEachWaitRefused(t, handler, apicode.WriteConflict.Status(), func(nth int) *http.Request {
		request := apitest.NewDispatchRequest(t, http.MethodPost, path, map[string]any{"status": "in_progress"}, "alice")
		request.Header.Set("Idempotency-Key", fmt.Sprintf("conflicts-%d", nth))
		return request
	})
	for _, line := range apitest.ErrorLines(logged) {
		if !strings.Contains(line, "code=WRITE_CONFLICT") {
			t.Errorf("a write that met another and was then refused its wait logged %q", line)
		}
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
