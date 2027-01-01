package redeliver

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

func FixJitter(t *testing.T, draw func(n time.Duration) time.Duration) {
	t.Helper()
	saved := jittered
	jittered = func(d time.Duration) time.Duration { return d - draw(d/10) }
	t.Cleanup(func() { jittered = saved })
}

const PendingPrefix = pendingPrefix

func PendingKey(at time.Time, guid string) string { return pendingKey(pendingPrefix, at, guid) }

func RecordKey(hook, guid string) string { return (&Sweeper{Hook: hook}).recordKey(guid) }

const CursorOverlap = cursorOverlap

var Backoff = requestBackoff.Ceiling

func (s *Sweeper) RunUnderLease(ctx context.Context, interval time.Duration, exclusive duty.ExclusiveFunc) {
	s.run(ctx, interval, nil, exclusive)
}

func (s *Sweeper) RunPass(ctx context.Context) (Report, error) { return s.sweepAndReport(ctx) }
