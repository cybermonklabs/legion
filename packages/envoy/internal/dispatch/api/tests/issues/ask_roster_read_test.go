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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
			served.Rosters.Ttl = aheadTTL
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
			testwait.Receive(t, "the fetch "+list+" started to end once the listener answered", core.RosterFetchStoredForTest(fetch))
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

func TestAnAskListAnswersTheNewerRosterAnotherProcessStoredWhileItHeldItsSnapshot(t *testing.T) {
	t.Parallel()
	for index, list := range []string{"the Inbox", "the ask list"} {
		t.Run(list, func(t *testing.T) {
			t.Parallel()
			roster, snapshot := &apitest.FakeRoster{}, &testserver.HeldSnapshot{}
			roster.Set("s1")
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: testserver.RosterListenerURL(t, roster), Clock: clocktest.Held(), Tracer: snapshot})
			served.Rosters.Ttl = apitest.PastTheRun
			other, _ := secondRouteStatusServer(t, served)
			testserver.OpenAskAs(t, handler, apitest.RoutedIssueKey(t, handler, "session:s1"), "s1", "Routed question?")
			apitest.RoundTripSeedRead[json.RawMessage](t, handler, "/api/v2/agents")
			testserver.ExpireStoredRoster(t, served)
			before := roster.Lookups.Load()
			snapshot.Act = func() {
				apitest.RoundTripSeedRead[json.RawMessage](t, handler, "/api/v2/agents")
				testserver.ExpireStoredRoster(t, served)
				roster.End("s1")
				apitest.RoundTripSeedRead[json.RawMessage](t, other, "/api/v2/agents")
			}
			snapshot.Armed.Store(true)
			read := apitest.DispatchRequest(t, handler, http.MethodGet, apitest.RoutedListTargets[index], nil, "alice")
			apitest.RequireRoundTripSeedResponse(t, read, http.StatusOK, "read "+list)
			if snapshot.Armed.Load() {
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

func TestAQueuedRosterReadAnswersTheRosterItsQueryNamed(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("s1")
	_, _, served := testserver.CachedRouteStatusServer(t, roster)
	served.Rosters.Ttl = apitest.PastTheRun
	stored := readRoster(t, served, t.Context())
	var batch pgx.Batch
	read := served.QueueRouteRoster(&batch)
	core.RosterCacheKeepForTest(&served.Rosters, core.RouteRosterSentAtForTest(core.BuildRouteRosterForTest(nil), core.RouteRosterSentForTest(stored).Add(time.Second)))
	if err := served.Deps.Store.Pool.SendBatchInOneTrip(t.Context(), &batch).Close(); err != nil {
		t.Fatalf("read the stored answer: %v", err)
	}
	got, err := core.QueuedRouteRosterFinishForTest(read, t.Context(), served.Server, true)
	if err != nil || !core.RouteRosterSentForTest(got).Equal(core.RouteRosterSentForTest(stored)) || core.RouteRosterStateForTest(got, "s1") != envoy.StateLive {
		t.Fatalf("a roster kept between the read's query and its answer gave the answer sent at %s with s1 %s (%v), want the stored one sent at %s with s1 live",
			core.RouteRosterSentForTest(got), core.RouteRosterStateForTest(got, "s1"), err, core.RouteRosterSentForTest(stored))
	}
}
