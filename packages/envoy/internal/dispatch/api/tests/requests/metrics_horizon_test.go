//go:build testhooks

package requests_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

func awaitHorizonTick(t *testing.T, horizonClock *clocktest.Fake, start, at time.Time) {
	t.Helper()
	horizonClock.Set(at)
	next := start.Add((at.Sub(start)/platform.HorizonObserveEveryForTest + 1) * platform.HorizonObserveEveryForTest)
	horizonClock.AwaitArmedCountAt(t, "the next observation of both horizons, each armed once the one before "+at.Format(time.TimeOnly)+" returned", next, 2)
}

// The horizon's lag is the age of its oldest observation not yet proven, which an event write
// older than that observation holds: the server observes its horizon every horizonObserveEvery,
// so with an event insert held open and a later event committed, the observation at the first
// tick waits, and 11 s later on the horizon's clock the gauge reads 11, past 10. Once the insert
// commits, the next tick's observation proves it and the gauge reads 0, with no reader of the
// event log observing, and it stays 0 on the idle process at the ticks after.
func TestHorizonLagRisesWhileAnOlderWriterHoldsAndClears(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	horizonClock := clocktest.New(start)
	registry := metrics.New()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Metrics: registry, HorizonClock: horizonClock})
	api.ServerBackgroundForTest(served).StartHorizonObserver()
	lag := func() int64 {
		t.Helper()
		read, ok := gaugeOf(t, registry, platform.HorizonLagSecondsForTest, "")
		if !ok {
			t.Fatalf("the scrape holds no %s sample", platform.HorizonLagSecondsForTest)
		}
		return read
	}
	horizonClock.AwaitArmedCountAt(t, "the first observation of both horizons", start.Add(platform.HorizonObserveEveryForTest), 2)
	issue := testserver.CreatePlainIssue(t, handler, "TEST")
	if read := lag(); read != 0 {
		t.Fatalf("before any observation the lag reads %d, want 0", read)
	}

	_, release := apitest.HoldEventInsert(t, database)
	apitest.RenameIssue(t, handler, issue, "Renamed while an older event insert is open")
	held := start.Add(platform.HorizonObserveEveryForTest)
	awaitHorizonTick(t, horizonClock, start, held)
	awaitHorizonTick(t, horizonClock, start, held.Add(11*time.Second))
	if read := lag(); read <= 10 {
		t.Fatalf("11 s after the observation an open event insert held, the lag reads %d, want more than 10", read)
	}

	release()
	next := held.Add(11*time.Second + platform.HorizonObserveEveryForTest)
	awaitHorizonTick(t, horizonClock, start, next)
	if read := lag(); read != 0 {
		t.Fatalf("at the first observation after the insert committed the lag reads %d, want 0", read)
	}
	for tick := range 2 {
		awaitHorizonTick(t, horizonClock, start, next.Add(time.Duration(tick+1)*platform.HorizonObserveEveryForTest))
		if read := lag(); read != 0 {
			t.Fatalf("at idle observation %d the lag reads %d, want 0", tick+1, read)
		}
	}
}

// TestTheObserverMovesTheRequestsHorizonWithNoRequest: a list of what changed waits only a moment for an
// older event write that stays open, and then answers up to what its horizon has proven. No request
// before it has moved that horizon here, so without an observer of its own it has proven nothing.
func TestTheObserverMovesTheRequestsHorizonWithNoRequest(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	horizonClock := clocktest.New(start)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Metrics: metrics.New(), HorizonClock: horizonClock})
	issue := testserver.CreatePlainIssue(t, handler, "TEST")
	api.ServerBackgroundForTest(served).StartHorizonObserver()
	first := start.Add(platform.HorizonObserveEveryForTest)
	horizonClock.AwaitArmedCountAt(t, "the first observation of both horizons", first, 2)
	awaitHorizonTick(t, horizonClock, start, first)

	_, release := apitest.HoldEventInsert(t, database)
	defer release()
	changed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?changed_after=0", nil, "alice")
	if changed.Code != http.StatusOK || !strings.Contains(changed.Body.String(), `"`+issue+`"`) {
		t.Errorf("with an older event write open, the changes since the start leave out %s, which the observer had proven final: %d %s", issue, changed.Code, changed.Body)
	}
}

// TestOnlyAProcessWithALivePagesPoolObservesTwoHorizons: what waits for the safe horizon without that pool,
// as the observer of a worker process does, reads on the horizon's own pool and not behind the requests.
func TestOnlyAProcessWithALivePagesPoolObservesTwoHorizons(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, live := range []bool{false, true} {
		if live {
			if err := database.Pool.OpenLive(); err != nil {
				t.Fatalf("open the live pages' pool: %v", err)
			}
		}
		server := &core.Server{Deps: core.Deps{Store: database}}
		if apart := server.LiveHorizon() != server.Horizon(); apart != live {
			t.Errorf("with the live pages' pool open %t, their horizon is apart from the requests' %t", live, apart)
		}
	}
}
