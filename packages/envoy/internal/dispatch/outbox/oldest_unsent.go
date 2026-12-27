package outbox

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OldestUnsentMetric is the gauge of the age, in whole seconds, of the oldest committed event the
// outbox still owes a destination, served by the process that holds the publisher hold alone.
const OldestUnsentMetric = "envoy_dispatch_outbox_oldest_unsent_seconds"

const (
	oldestUnsentReadEvery = 5 * time.Second
	oldestUnsentStale     = 30 * time.Second
)

const readOldestUnsentSQL = `
	select least(
		(select min(created_at) from events
		 where published_at is null and next_attempt_at is null
		   and (payload ->> 'pending') is distinct from 'true'),
		(select min(created_at) from events
		 where published_at is null and next_attempt_at is not null
		   and (payload ->> 'pending') is distinct from 'true'))
`

type oldestUnsent struct {
	clock   clock.Clock
	mu      sync.Mutex
	serving bool
	tried   time.Time
	read    time.Time
	failed  bool
	oldest  *time.Time
}

func newOldestUnsent(c clock.Clock) *oldestUnsent {
	return &oldestUnsent{clock: c}
}

func (u *oldestUnsent) serve(serving bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.serving = serving
	u.tried = time.Time{}
}

func (u *oldestUnsent) readIfDue(ctx context.Context, pool *store.Pool, at time.Time) {
	u.mu.Lock()
	due := u.serving && (u.tried.IsZero() || at.Sub(u.tried) >= oldestUnsentReadEvery)
	if due {
		u.tried = at
	}
	u.mu.Unlock()
	if !due {
		return
	}
	var oldest *time.Time
	err := pool.QueryRow(ctx, readOldestUnsentSQL).Scan(&oldest)
	u.mu.Lock()
	defer u.mu.Unlock()
	if err != nil {
		u.failed = true
		if ctx.Err() == nil {
			slog.Warn("dispatch outbox: read the oldest unsent event", "error", err)
		}
		return
	}
	u.failed, u.read, u.oldest = false, at, oldest
}

func (u *oldestUnsent) readEvery(ctx context.Context, pool *store.Pool) {
	ticks := clock.NewTicker(u.clock, oldestUnsentReadEvery, true)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case fired := <-ticks.C():
			if ctx.Err() != nil {
				return
			}
			ticks.Took()
			u.readIfDue(ctx, pool, fired)
			ticks.Next()
		}
	}
}

func (u *oldestUnsent) value() (int64, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.clock.Now()
	if !u.serving || u.failed || u.read.IsZero() || now.Sub(u.read) > oldestUnsentStale {
		return 0, false
	}
	if u.oldest == nil {
		return 0, true
	}
	return int64(max(now.Sub(*u.oldest), 0) / time.Second), true
}
