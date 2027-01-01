//go:build testhooks

package routes_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

func awaitHorizonTick(t *testing.T, horizonClock *clocktest.Fake, start, at time.Time) {
	t.Helper()
	horizonClock.Set(at)
	next := start.Add((at.Sub(start)/platform.HorizonObserveEveryForTest + 1) * platform.HorizonObserveEveryForTest)
	horizonClock.AwaitArmedAt(t, "the horizon's next observation, armed once the one before "+at.Format(time.TimeOnly)+" returned", next)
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
	horizonClock.AwaitArmedAt(t, "the horizon's first observation", start.Add(platform.HorizonObserveEveryForTest))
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
