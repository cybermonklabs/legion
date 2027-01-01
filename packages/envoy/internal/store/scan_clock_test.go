package store

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func openOnScanClock(t testing.TB, ctx context.Context, conn *natsgo.Conn, options ...OpenOption) (*Registry, error) {
	t.Helper()
	withTimers := append([]OpenOption{WithTimerClock(clocktest.New(registryClockStart)), WithRequestWait(untilGiveUp(t))}, options...)
	registry, err := Open(ctx, conn, withTimers...)
	if registry != nil {
		t.Cleanup(registry.StopWatch)
	}
	return registry, err
}

func untilGiveUp(t testing.TB) time.Duration {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return max(time.Until(end), time.Millisecond)
	}
	return time.Duration(math.MaxInt64)
}
