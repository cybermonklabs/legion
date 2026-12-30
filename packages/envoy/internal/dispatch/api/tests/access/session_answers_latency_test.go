//go:build testhooks

package access_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestTheAnswersReadIsTimedAsTheAccessLogTimesIt(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.November, 22, 12, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
	instants := make(chan time.Time, 8)
	latency := sessionanswers.NewLatency(func() time.Time {
		now := fake.Now()
		instants <- now
		return now
	})
	deps.AnswersLatency = latency
	records := &logtest.Recorder{}
	deps.Logger = slog.New(records)
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })
	const answers = "/api/v1/agents/" + apitest.AnswersSession + "/answers"

	if response := apitest.DispatchRequest(t, mux, http.MethodGet, answers, nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("the unheld read answered %d: %s", response.Code, response.Body.String())
	}
	began, ended := nextInstant(t, instants, "an unheld read's begin"), nextInstant(t, instants, "an unheld read's end")
	requireTimedAsLogged(t, records, answersRoute, 0, ended.Sub(began))
	if latency.Slow(ended) {
		t.Errorf("a read timed %v, under %v, is a slow read once it ended", ended.Sub(began), sessionanswers.SlowRead)
	}

	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the read: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(t.Context(), `lock table message_deliveries in access exclusive mode`); err != nil {
		t.Fatalf("lock message_deliveries: %v", err)
	}
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() { responses <- apitest.DispatchRequest(t, mux, http.MethodGet, answers, nil, "alice") }()
	began = nextInstant(t, instants, "the held read's begin")
	apitest.WaitForDatabaseLocks(t, holder, 1)
	held := began.Add(900 * time.Millisecond)
	fake.Set(held)
	if !latency.Slow(held) {
		t.Error("a read that has run 900 ms and not ended is no slow read")
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("release message_deliveries: %v", err)
	}
	if response := apitest.AwaitResponse(t, responses); response.Code != http.StatusOK {
		t.Fatalf("the held read answered %d: %s", response.Code, response.Body.String())
	}
	ended = nextInstant(t, instants, "the held read's end")
	if took := ended.Sub(began); took != 900*time.Millisecond {
		t.Fatalf("the held read was timed %v; the clock moved 900 ms while the lock held it", took)
	}
	if !latency.Slow(ended.Add(sessionanswers.SlowWithin - time.Millisecond)) {
		t.Errorf("a read that took over %v is no slow read just under %v after its end", sessionanswers.SlowRead, sessionanswers.SlowWithin)
	}
	if latency.Slow(ended.Add(sessionanswers.SlowWithin)) {
		t.Errorf("a read that took over %v is still a slow read %v after its end", sessionanswers.SlowRead, sessionanswers.SlowWithin)
	}
	requireTimedAsLogged(t, records, answersRoute, 1, ended.Sub(began))

	if response := apitest.DispatchRequest(t, mux, http.MethodGet, "/api/v1/agents/"+apitest.AnswersSession+"/messages", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("the session's messages answered %d: %s", response.Code, response.Body.String())
	}
	select {
	case instant := <-instants:
		t.Errorf("a read of the session's messages was timed (at %v)", instant)
	default:
	}
}

// If this test fails because it is brittle, delete it.
func TestTheV2AnswersReadIsTimedToo(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, time.November, 22, 12, 0, 0, 0, time.UTC))
	_, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: fake})
	instants := make(chan time.Time, 8)
	deps.AnswersLatency = sessionanswers.NewLatency(func() time.Time {
		now := fake.Now()
		instants <- now
		return now
	})
	records := &logtest.Recorder{}
	deps.Logger = slog.New(records)
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), deps)
	testcleanup.Add(t, func() { testserver.WaitBackgroundOf(t, served) })

	if response := apitest.DispatchRequest(t, mux, http.MethodGet, "/api/v2/agents/"+apitest.AnswersSession+"/answers", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("the /api/v2 answers read answered %d: %s", response.Code, response.Body.String())
	}
	began, ended := nextInstant(t, instants, "the /api/v2 read's begin"), nextInstant(t, instants, "the /api/v2 read's end")
	requireTimedAsLogged(t, records, "/api/v2/agents/{session_id}/answers", 0, ended.Sub(began))

	if response := apitest.DispatchRequest(t, mux, http.MethodGet, "/api/v2/agents/"+apitest.AnswersSession+"/messages", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("the session's /api/v2 messages answered %d: %s", response.Code, response.Body.String())
	}
	select {
	case instant := <-instants:
		t.Errorf("an /api/v2 read of the session's messages was timed (at %v)", instant)
	default:
	}
}

func nextInstant(t *testing.T, instants <-chan time.Time, what string) time.Time {
	t.Helper()
	return testwait.Receive(t, "the Latency to read "+what, instants)
}

const answersRoute = "/api/v1/agents/{session_id}/answers"

func requireTimedAsLogged(t *testing.T, records *logtest.Recorder, pattern string, n int, timed time.Duration) {
	t.Helper()
	var reads []int64
	for _, record := range records.Records() {
		if record.Message != accesslog.Message {
			continue
		}
		route, elapsed := "", int64(-1)
		record.Attrs(func(attr slog.Attr) bool {
			switch {
			case attr.Key == "route":
				route = attr.Value.String()
			case attr.Key == "elapsed_ms" && attr.Value.Kind() == slog.KindInt64:
				elapsed = attr.Value.Int64()
			}
			return true
		})
		if route == pattern {
			reads = append(reads, elapsed)
		}
	}
	if len(reads) <= n {
		t.Fatalf("the access log holds %d answers reads (elapsed_ms %v); want a line for read %d", len(reads), reads, n)
	}
	elapsed := reads[n]
	if elapsed < 0 {
		t.Fatalf("the access-log line of answers read %d carries no elapsed_ms", n)
	}
	if ms := timed.Milliseconds(); ms != elapsed {
		t.Errorf("answers read %d was timed %v; its access-log line records elapsed_ms=%d", n, timed, elapsed)
	}
}
