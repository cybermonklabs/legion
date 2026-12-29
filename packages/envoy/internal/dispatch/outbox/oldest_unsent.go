package outbox

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OldestUnsentMetric is the gauge of the age, in whole seconds, of the oldest thing the outbox
// still owes: a committed event it has not published, a pending delivery intent, or a role's
// expired copy it has yet to keep again. The last two can outlast their event, so each counts from
// its own row. An intent that a later release sends is not owed here (model.LaterReleaseIntentSQL).
// The process that holds the publisher hold alone serves it.
const OldestUnsentMetric = "envoy_dispatch_outbox_oldest_unsent_seconds"

const (
	oldestUnsentReadEvery = 5 * time.Second
	oldestUnsentStale     = 30 * time.Second
)

var oldestUnsentTimestamp = `
	least(
		(select min(created_at) from events
		 where published_at is null and next_attempt_at is null
		   and (payload ->> 'pending') is distinct from 'true'),
		(select min(created_at) from events
		 where published_at is null and next_attempt_at is not null
		   and (payload ->> 'pending') is distinct from 'true'),
		(select min(d.created_at) from delivery_intents d where d.state = 'pending'
		   and not ` + model.LaterReleaseIntentSQL("d") + `),
		(select min(received_at) from outbox_role_copy_expiries where settled_at is null))
`

var readOldestUnsentSQL = `select ` + oldestUnsentTimestamp

var readMarkedOldestUnsentSQL = `select least(` + oldestUnsentTimestamp + `,
	(select min(received_at) from outbox_marked_role_copy_expiries where settled_at is null))`

type oldestUnsent struct {
	clock  clock.Clock
	mu     sync.Mutex
	read   time.Time
	failed bool
	oldest *time.Time
}

func newOldestUnsent(c clock.Clock) *oldestUnsent {
	return &oldestUnsent{clock: c}
}

func (u *oldestUnsent) readAt(ctx context.Context, pool *store.Pool, at time.Time) {
	var oldest *time.Time
	err := pool.QueryRow(ctx, readMarkedOldestUnsentSQL).Scan(&oldest)
	if store.ReadSQLState(err).Is(pgerrcode.UndefinedTable) {
		err = pool.QueryRow(ctx, readOldestUnsentSQL).Scan(&oldest)
	}
	u.mu.Lock()
	u.failed = err != nil
	if err == nil {
		u.read, u.oldest = at, oldest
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
		u.read = time.Time{}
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
	now := u.clock.Now()
	if u.failed || u.read.IsZero() || now.Sub(u.read) > oldestUnsentStale {
		return 0, false
	}
	if u.oldest == nil {
		return 0, true
	}
	return int64(max(now.Sub(*u.oldest), 0) / time.Second), true
}
