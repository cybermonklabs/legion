package events

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A draw cannot pass the new value unless 60,000 ids are drawn within that one statement.
const raiseIDsMargin = 60_000

func lockEventIDs(ctx context.Context, tx pgx.Tx) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('dispatch-event-ids'))`); err != nil {
		return fmt.Errorf("lock the event id raise: %w", err)
	}
	return nil
}

// RaiseIDs raises the event sequence to the database's clock in milliseconds when it stands more
// than sixty seconds behind, before a process writes events. Raisers serialize on an advisory lock
// so none writes an older clock over a newer one, and event writers need not wait for the raise.
func RaiseIDs(ctx context.Context, pool *store.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the event sequence raise: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockEventIDs(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select setval('public.events_id_seq', c.millis, true)
		from public.events_id_seq, (select (extract(epoch from clock_timestamp()) * 1000)::bigint as millis) c
		where last_value < c.millis - $1`, raiseIDsMargin); err != nil {
		return fmt.Errorf("raise event ids to the database clock: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the event sequence raise: %w", err)
	}
	return nil
}
