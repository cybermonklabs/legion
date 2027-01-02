package outbox

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OldestUnsentMetric is the gauge of the age, in whole seconds, of the oldest thing the outbox
// still owes: a committed event it has not published, a pending delivery intent, or a role's
// expired copy it has yet to keep again. The last two can outlast their event, so each counts from
// its own row. It is the age when the gauge's last read was answered, and the gauge reads every 5
// seconds: between two reads the value stands still, since what was owed at a read can be sent right
// after it.
// Each process that runs the outbox with NATS serves it, whether or not it holds the publisher hold:
// while NATS is down no process holds it.
const OldestUnsentMetric = "envoy_dispatch_outbox_oldest_unsent_seconds"

const (
	oldestUnsentReadEvery = 5 * time.Second
	oldestUnsentStale     = 30 * time.Second
)

const readOldestUnsentSQL = `
	select least(
		(select created_at from event_delivery_outstanding order by created_at, id limit 1),
		(select min(created_at) from delivery_intents where state = 'pending'),
		(select min(received_at) from outbox_role_copy_expiries where settled_at is null))
`

type oldestUnsent struct {
	clock clock.Clock
	mu    sync.Mutex
	// A read can wait for a connection or a lock, and then finds an event that committed after it began. So the age
	// counts to answered, and a sample ends oldestUnsentStale after began, since its answer can be as old as that.
	began, answered time.Time
	failed          bool
	oldest          *time.Time
}

func newOldestUnsent(c clock.Clock) *oldestUnsent {
	return &oldestUnsent{clock: c}
}

func (u *oldestUnsent) readAt(ctx context.Context, pool *store.Pool, at time.Time) {
	var oldest *time.Time
	reading, done := u.clock.WithTimeout(ctx, oldestUnsentStale)
	defer done()
	err := pool.QueryRow(reading, readOldestUnsentSQL).Scan(&oldest)
	answered := u.clock.Now()
	u.mu.Lock()
	u.failed = err != nil
	if err == nil {
		u.began, u.answered, u.oldest = at, answered, oldest
	}
	u.mu.Unlock()
	if err != nil && ctx.Err() == nil {
		slog.Warn("dispatch outbox: read the oldest unsent event", "error", err)
	}
}

func (u *oldestUnsent) readEvery(ctx context.Context, pool *store.Pool) {
	ticks := clock.NewTicker(u.clock, oldestUnsentReadEvery, true)
	defer ticks.Stop()
	defer func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		u.began = time.Time{}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks.C():
			if ctx.Err() != nil {
				return
			}
			u.readAt(ctx, pool, ticks.Took())
			ticks.Next()
		}
	}
}

func (u *oldestUnsent) value() (int64, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.failed || u.began.IsZero() || u.clock.Now().Sub(u.began) > oldestUnsentStale {
		return 0, false
	}
	if u.oldest == nil {
		return 0, true
	}
	return int64(max(u.answered.Sub(*u.oldest), 0) / time.Second), true
}
