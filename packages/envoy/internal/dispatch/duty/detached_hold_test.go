package duty_test

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A lease session that the pool detached at the lease exit leaves the pool, so the pool's
// BeforeClose never sees it: its own close ends the lease's hold, and the hold histogram counts it
// once the callback returns.
func TestADetachedLeaseSessionEndsItsHoldWhenItCloses(t *testing.T) {
	// Not parallel: the lock timers are the process's own, so a parallel lease would count too.
	met := metrics.New()
	advisorystore.Instrument(met)
	database := storetest.Open(t)
	leases := leasesOf(t, database)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()

	before := leaseHolds(t, met)
	entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	releaseCallback := sync.OnceFunc(func() { close(release) })
	go func() {
		defer close(returned)
		duty.Exclusive(ctx, nil, leases, "detached-hold", tickDue, time.Hour, func(context.Context) {
			close(entered)
			<-release
		})
	}()
	defer func() {
		stop()
		releaseCallback()
		testwait.Receive(t, "the leased callback to end during cleanup", returned)
	}()
	testwait.Receive(t, "the leased callback to start", entered)
	stop()
	database.Pool.ArmLeaseExit(time.Now())
	testwait.Returns(t, "the pool to close while the callback is still held", database.Pool.Close)
	releaseCallback()
	testwait.Receive(t, "the cancelled pass to close its detached session", returned)

	if got := leaseHolds(t, met) - before; got != 1 {
		t.Fatalf("duty-lease holds counted after the detached session closed: %d, want 1", got)
	}
}

// leaseHolds is the count of duty-lease holds the hold histogram has observed.
func leaseHolds(t *testing.T, met *metrics.Registry) int {
	t.Helper()
	const prefix = `envoy_dispatch_advisory_lock_hold_seconds_count{lock="duty-lease"} `
	for line := range strings.SplitSeq(string(met.Text("envoy_dispatch_advisory_lock_hold_seconds")), "\n") {
		if value, ok := strings.CutPrefix(line, prefix); ok {
			n, err := strconv.Atoi(value)
			if err != nil {
				t.Fatalf("parse %q: %v", line, err)
			}
			return n
		}
	}
	return 0
}
