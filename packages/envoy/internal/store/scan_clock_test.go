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
