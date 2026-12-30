//go:build testhooks

package issues_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An ask list reads the stored listener answer inside its own batch, not through readRouteRoster.
// Where that answer is due to expire within the lead, the list answers it at once and starts the
// one next fetch: it returns while the listener still holds that fetch's call. The next read
// answers what that fetch stored, with no other call.
func TestAnAskListThatReadsAnAnswerDueToExpireFetchesTheNext(t *testing.T) {
	t.Parallel()
	for index, list := range []string{"the Inbox", "the ask list"} {
		t.Run(list, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			var held atomic.Bool
			gate := make(chan struct{})
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/sessions" {
					http.NotFound(w, r)
					return
				}
				calls.Add(1)
				if held.Load() {
					<-gate
				}
				_, _ = w.Write([]byte(`[{"session_id":"ses-next","title":"worker","roles":["sre"]}]`))
			}))
			var once sync.Once
			release := func() { once.Do(func() { close(gate) }) }
			testcleanup.Add(t, listener.Close)
			testcleanup.Add(t, release)
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held()})
			(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = aheadTTL
			testserver.OpenAskAs(t, handler, apitest.RoutedIssueKey(t, handler, "role:sre"), "ses-asks", "Routed question?")
			seedStoredAnswer(t, served, withinTheLead)
			setLastFetch(served, aheadFetch)
			before := calls.Load()
			held.Store(true)

			var read *httptest.ResponseRecorder
			testwait.Returns(t, list+" to answer while the listener holds the fetch it started", func() {
				read = apitest.DispatchRequest(t, handler, http.MethodGet, apitest.RoutedListTargets[index], nil, "alice")
			})
			requireAskListHolder(t, read, list+" within the lead", "ses-old")
			apitest.AwaitCalls(t, &calls, before+1)
			fetch := rosterFetchInFlight(served)
			if fetch == nil {
				t.Fatalf("no fetch is in flight while the listener holds a call, want the one %s started", list)
			}
			release()
			testwait.Receive(t, "the fetch "+list+" started to end once the listener answered", core.RosterFetchDoneForTest(fetch))
			read = apitest.DispatchRequest(t, handler, http.MethodGet, apitest.RoutedListTargets[index], nil, "alice")
			requireAskListHolder(t, read, list+" after the fetch", "ses-next")
			if got := calls.Load() - before; got != 1 {
				t.Errorf("%s made %d listener calls, want the fetch ahead's 1", list, got)
			}
		})
	}
}

func requireAskListHolder(t *testing.T, read *httptest.ResponseRecorder, what, holder string) {
	t.Helper()
	apitest.RequireRoundTripSeedResponse(t, read, http.StatusOK, "read "+what)
	if want := `"route_holder":"` + holder + `"`; !strings.Contains(read.Body.String(), want) {
		t.Errorf("%s answered %s, want %s", what, read.Body.String(), want)
	}
}

// While an ask list holds its snapshot, this process stores a listener answer that keeps the
// route's session, and another process then stores a newer one without it. The list saw only the
// expired answer of its snapshot, so it reads the stored row again and answers the other process's
// newer answer, not this process's own copy, and asks the listener nothing.
func TestAnAskListAnswersTheNewerRosterAnotherProcessStoredWhileItHeldItsSnapshot(t *testing.T) {
	t.Parallel()
	for index, list := range []string{"the Inbox", "the ask list"} {
		t.Run(list, func(t *testing.T) {
			t.Parallel()
			roster, snapshot := &apitest.FakeRoster{}, &heldSnapshot{}
			roster.Set("s1")
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: testserver.RosterListenerURL(t, roster), Clock: clocktest.Held(), Tracer: snapshot})
			(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
			other, _ := secondRouteStatusServer(t, served)
			testserver.OpenAskAs(t, handler, apitest.RoutedIssueKey(t, handler, "session:s1"), "s1", "Routed question?")
			apitest.RoundTripSeedRead[json.RawMessage](t, handler, "/api/v1/agents")
			testserver.ExpireStoredRoster(t, served)
			before := roster.Lookups.Load()
			snapshot.act = func() {
				apitest.RoundTripSeedRead[json.RawMessage](t, handler, "/api/v1/agents")
				testserver.ExpireStoredRoster(t, served)
				roster.End("s1")
				apitest.RoundTripSeedRead[json.RawMessage](t, other, "/api/v1/agents")
			}
			snapshot.armed.Store(true)
			read := apitest.DispatchRequest(t, handler, http.MethodGet, apitest.RoutedListTargets[index], nil, "alice")
			apitest.RequireRoundTripSeedResponse(t, read, http.StatusOK, "read "+list)
			if snapshot.armed.Load() {
				t.Fatalf("%s never read its rows in a batch, so nothing was stored behind its snapshot", list)
			}
			if want := `"route_status":"` + model.RouteNoHolder + `"`; !strings.Contains(read.Body.String(), want) {
				t.Errorf("%s answered %s, want %s: the other process's newer answer no longer lists the session", list, read.Body.String(), want)
			}
			if got := roster.Lookups.Load() - before; got != 2 {
				t.Errorf("the listener saw %d calls, want one from each process and none from %s", got, list)
			}
		})
	}
}

// A queued read names the answer that the process kept when it was queued, so the stored row leaves
// that answer out. An answer kept between the query and its row is another one and is not the read's.
func TestAQueuedRosterReadAnswersTheRosterItsQueryNamed(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("s1")
	_, _, served := testserver.CachedRouteStatusServer(t, roster)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	stored := readRoster(t, served, t.Context())
	var batch pgx.Batch
	read := api.ServerQueueRouteRosterForTest(served, &batch)
	later := core.BuildRouteRosterForTest(nil)
	later.Sent = stored.Sent.Add(time.Second)
	core.RosterCacheKeepForTest(api.ServerRostersForTest(served), later)
	if err := api.ServerDepsForTest(served).Store.Pool.SendBatchInOneTrip(t.Context(), &batch).Close(); err != nil {
		t.Fatalf("read the stored answer: %v", err)
	}
	got, err := core.QueuedRouteRosterFinishForTest(read, t.Context(), served.Server)
	if err != nil || !got.Sent.Equal(stored.Sent) || core.RouteRosterStateForTest(got, "s1") != envoy.StateLive {
		t.Fatalf("a roster kept between the read's query and its answer gave the answer sent at %s with s1 %s (%v), want the stored one sent at %s with s1 live",
			got.Sent, core.RouteRosterStateForTest(got, "s1"), err, stored.Sent)
	}
}
