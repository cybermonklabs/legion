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

// The default fake keeps scan idle timers and claim cleanup windows from expiring under
// parallel test load. Use the remaining test budget for JetStream requests so a late answer
// does not incur a separate 10 s timeout. A test can override either bound with its own options.
//
// The registry's watchers are tied to the test, even if the test uses a shorter context for Open.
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
