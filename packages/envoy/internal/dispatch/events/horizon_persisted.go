package events

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const persistHorizonSQL = `
	insert into event_horizon (id, safe, safe_at)
	select 1, e.id, e.created_at from public.events e where e.id = $1 and e.created_at = $2
	on conflict (id) do update set safe = excluded.safe, safe_at = excluded.safe_at, updated_at = now()
	where event_horizon.safe < excluded.safe
		or not exists (select 1 from public.events e where e.id = event_horizon.safe and e.created_at = event_horizon.safe_at)
`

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
