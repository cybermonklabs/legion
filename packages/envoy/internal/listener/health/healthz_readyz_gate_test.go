package health

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/listener/healthtest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/listener/startup"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestHealthzReadyzAnswers503UntilTheV1GateOpens(t *testing.T) {
	t.Parallel()
	gate := startup.NewGate("v1", logging.NewWithWriter("test-machine", io.Discard))
	var served atomic.Pointer[Parts]
	handler := ReadyzHandler(gate, &served)
	get := func() healthtest.Readyz {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return healthtest.ReadReadyz(t, recorder.Result())
	}
	if got := get(); got != (healthtest.Readyz{Code: http.StatusServiceUnavailable, Status: "starting"}) {
		t.Errorf("/readyz while /v1 is closed = %+v, want 503 starting", got)
	}
	gate.Open(http.NewServeMux())
	if got := get(); got != (healthtest.Readyz{Code: http.StatusServiceUnavailable, Status: "starting"}) {
		t.Errorf("/readyz once the gate is open, before /v1's dependencies are published = %+v, want 503 starting", got)
	}
	client, err := bus.Connect([]string{testnats.URL(t)}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect the listener's bus: %v", err)
	}
	t.Cleanup(client.Close)
	served.Store(&Parts{Client: client})
	if got := get(); got != (healthtest.Readyz{Code: http.StatusOK, Status: "serving"}) {
		t.Errorf("/readyz once /v1 is open and its bus answers = %+v, want 200 serving", got)
	}
}

func TestHealthzReadyzAnswers503UntilTheCICacheServesOnceAndThenStaysServingThroughARefill(t *testing.T) {
	t.Parallel()
	client, err := bus.Connect([]string{testnats.URL(t)}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect the listener's bus: %v", err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Conn)
	logger := logging.NewWithWriter("test-machine", io.Discard)
	ci, err := cistore.Open(testwait.Context(t), client.Conn, logger)
	if err != nil {
		t.Fatalf("open the CI store: %v", err)
	}
	t.Cleanup(ci.StopWatch)
	hold, release := parttest.NewRelease(t)
	watchClock := &parttest.Clock{At: time.Now()}
	replaceCIWatcher(t, ci, func(kv jetstream.KeyValue) jetstream.KeyValue { return heldScanKV{KeyValue: kv, release: hold} },
		kvwatch.WithNow(watchClock.Now), kvwatch.WithRequestWait(parttest.UntilGiveUp(t)))
	gate := startup.NewGate("v1", logger)
	gate.Open(http.NewServeMux())
	var served atomic.Pointer[Parts]
	served.Store(&Parts{Client: client, CIStore: ci})
	handler := ReadyzHandler(gate, &served)
	get := func() healthtest.Readyz {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		return healthtest.ReadReadyz(t, recorder.Result())
	}
	serving := healthtest.Readyz{Code: http.StatusOK, Status: "serving"}

	if ci.CacheServable() {
		t.Fatal("the CI cache is servable with its first fill held, so this test covers nothing")
	}
	if got, want := get(), (healthtest.Readyz{Code: http.StatusServiceUnavailable, Status: "starting", Err: "ci cache refilling"}); got != want {
		t.Fatalf("/readyz with /v1 open and the bus answering before the CI cache's first fill = %+v, want %+v", got, want)
	}

	release()
	testwait.Eventually(t, "the CI cache's first fill", ci.CacheServable)
	if got := get(); got != serving {
		t.Fatalf("/readyz once the CI cache serves = %+v, want %+v", got, serving)
	}

	ci.Disconnected()
	watchClock.Advance(staleBound + time.Second)
	if ci.CacheServable() {
		t.Fatal("the CI cache is still servable past its stale bound, so the refill below covers nothing")
	}
	if got := get(); got != serving {
		t.Fatalf("/readyz of a listener that served while its CI cache refills = %+v, want %+v", got, serving)
	}
}

func TestHealthzReadyzAnswersAFrozenBus503AtItsBudget(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	client, err := bus.Connect([]string{uri}, bus.WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect the listener's bus through the server's relay: %v", err)
	}
	t.Cleanup(client.Close)
	gate := startup.NewGate("v1", logging.NewWithWriter("test-machine", io.Discard))
	gate.Open(http.NewServeMux())
	fake := clocktest.New(time.Unix(0, 0))
	var served atomic.Pointer[Parts]
	served.Store(&Parts{Client: client, clock: fake})
	handler := ReadyzHandler(gate, &served)
	serve := func() <-chan *httptest.ResponseRecorder {
		return routeAnswer(t, handler, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	}
	if got := healthtest.ReadReadyz(t, testwait.Receive(t, "/readyz with the bus answering", serve()).Result()); got != (healthtest.Readyz{Code: http.StatusOK, Status: "serving"}) {
		t.Fatalf("/readyz with the bus answering = %+v, want 200 serving", got)
	}

	t.Cleanup(server.Freeze(t))
	budgetEnd := fake.Now().Add(healthzBudget)
	answered := serve()
	armed := fake.AwaitArmed(t, "the /readyz budget", 1)
	if len(armed) != 1 || !armed[0].Equal(budgetEnd) {
		t.Fatalf("/readyz with the bus frozen armed %v on the listener's clock, want its budget alone, due at its arrival plus %s: %v", armed, healthzBudget, budgetEnd)
	}
	fake.Set(budgetEnd)
	want := healthtest.Readyz{Code: http.StatusServiceUnavailable, Status: "unavailable", Err: "nats unavailable"}
	if got := healthtest.ReadReadyz(t, testwait.Receive(t, "/readyz with the bus frozen to answer at its budget", answered).Result()); got != want {
		t.Fatalf("/readyz with the bus frozen = %+v, want 503 unavailable with the error %q", got, want.Err)
	}
}
