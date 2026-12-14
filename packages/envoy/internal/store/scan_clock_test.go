package store

import (
	"context"
	"math"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// openOnScanClock opens the registry on conn as Open does, with options, and returns what Open
// returned; a registry it returns is stopped when the test ends. Every Open of this package's tests
// goes through it.
//
// Before options it gives the registry a timer clock (WithTimerClock) that nothing moves: the clock
// the registry's key scans arm their idle bound on (kvwatch.ScanExistingKeysOn, roleClaimsUntil,
// the interest marker collector) and a claim's cleanup window (claimCleanupWindow) runs on, so
// neither ends under the parallel tests' load. It gives the time left to the shared give-up
// (untilGiveUp) as the JetStream MaxWait of its handles and watchers (WithRequestWait), the span the
// bus client of the connection waits (bustest.Answered), so a call the server answers late is not
// ended at 10 s. A case that starts one of the registry's loops passes a WithTimerClock of its own,
// which it moves, and a case that needs another wait passes a WithRequestWait of its own: options
// come after both, so the case's own wins.
func openOnScanClock(t testing.TB, ctx context.Context, conn *natsgo.Conn, options ...OpenOption) (*Registry, error) {
	t.Helper()
	withTimers := append([]OpenOption{WithTimerClock(clocktest.New(registryClockStart)), WithRequestWait(untilGiveUp(t))}, options...)
	registry, err := Open(ctx, conn, withTimers...)
	if registry != nil {
		t.Cleanup(registry.StopWatch)
	}
	return registry, err
}

// untilGiveUp is what is left until the shared wait gives up (testwait.GiveUpAt), for a client
// timeout of the cases' own that must end no wait of the test before the test command's guard does;
// under -timeout 0, where no wait gives up, it is the longest span a time.Duration holds.
func untilGiveUp(t testing.TB) time.Duration {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return max(time.Until(end), time.Millisecond)
	}
	return time.Duration(math.MaxInt64)
}
