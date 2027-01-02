package events

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// persistHorizonSQL writes H ($1) to event_horizon with $2, the created_at of the event at H as the
// observation that saw it read it, keeping the higher value, unless the row holds a value of a log
// since reset (no event at its safe carries its safe_at), which H replaces. It writes only while
// the event at H still carries $2: after a reset of the log, the row at that id, if any, is a new
// log's, whose created_at is not the one observed, and an H of the old log is never stamped as a
// value of the new one.
const persistHorizonSQL = `
	insert into event_horizon (id, safe, safe_at)
	select 1, e.id, e.created_at from public.events e where e.id = $1 and e.created_at = $2
	on conflict (id) do update set safe = excluded.safe, safe_at = excluded.safe_at, updated_at = now()
	where event_horizon.safe < excluded.safe
		or not exists (select 1 from public.events e where e.id = event_horizon.safe and e.created_at = event_horizon.safe_at)
`

// persistedHorizonSQL reads the persisted H when it is a value of the log as it stands now.
const persistedHorizonSQL = `
	select coalesce((select h.safe from event_horizon h
		join public.events e on e.id = h.safe and e.created_at = h.safe_at
		where h.id = 1), 0)
`

// PersistProven has the Horizon write its H to event_horizon as it advances, at most once every
// horizonPersistEvery, so a process that starts later can read the log above it (Persisted). Call it
// before the Horizon is shared.
func (h *Horizon) PersistProven() { h.persist = true }

// Persisted answers the H some process persisted (PersistProven), when it is a value of the event
// log as it stands now, and 0 when none is. Every event at or below it is final: finality is
// permanent, whichever process proved it. It runs one statement and waits on no transaction.
func (h *Horizon) Persisted(ctx context.Context) (int64, error) {
	var safe int64
	if err := h.db.QueryRow(ctx, persistedHorizonSQL).Scan(&safe); err != nil {
		return 0, fmt.Errorf("read the persisted event horizon: %w", err)
	}
	return safe, nil
}

// writePersisted writes safe to event_horizon (persistHorizonSQL) with safeAt, the created_at of
// its event as observed, on the observer's goroutine (run) after the callers that joined the
// observation have their answer and before the caller that started it has its own (finished). It
// writes nothing once a Reset has moved the generation past the one safe was proven in, checked
// under h.mu just before the write, and the statement itself writes nothing once the event at safe
// is another log's, which covers a reset of the log after that check. A try, successful or not, is
// the last one for horizonPersistEvery. A failed write is logged at most once every warnEvery and
// leaves the row as it was: a later process then reads the log above an older value.
func (h *Horizon) writePersisted(safe int64, safeAt time.Time, generation uint64) {
	h.mu.Lock()
	if generation != h.generation {
		h.persisting = false
		h.mu.Unlock()
		return
	}
	h.mu.Unlock()
	asked := h.clock.Now()
	ctx, cancel := context.WithTimeout(context.Background(), horizonPersistTimeout)
	defer cancel()
	batch := &pgx.Batch{}
	batch.Queue(persistHorizonSQL, safe, safeAt)
	results := h.db.SendBatch(ctx, batch)
	_, err := results.Exec()
	if closeErr := results.Close(); err == nil {
		err = closeErr
	}
	h.mu.Lock()
	now := h.clock.Now()
	h.persisting, h.persistedAt = false, now
	h.longest.persist = max(h.longest.persist, now.Sub(asked))
	warn := false
	if err == nil && generation == h.generation {
		h.persistedSafe = safe
	} else if err != nil && (h.persistWarnedAt.IsZero() || now.Sub(h.persistWarnedAt) >= h.warnEvery) {
		h.persistWarnedAt, warn = now, true
	}
	h.mu.Unlock()
	if warn {
		h.log().Warn("dispatch: could not persist the event horizon; a process that starts later may read more of the event log", "error", err)
	}
}
