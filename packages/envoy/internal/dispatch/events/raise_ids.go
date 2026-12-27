package events

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// No id repeats after a restore only while Dispatch draws at most 500 ids in any one second, those
// of rolled-back transactions included. Above that rate, a new event can get the id of a lost one.
// Envoy's stream then drops it as a repeat for up to 72 hours, and an agent whose program still has
// that id on record does not show it, with no error.
//
// A draw cannot pass the new value unless 60,000 ids are drawn within that one statement.
const raiseIDsMargin = 60_000

// store.ExecLockWait lifts the role's statement timeout from a lock wait, and a start sets no
// deadline of its own. So the raise bounds its wait for another raise, and all of itself: the
// connection, each answer of the server and the commit.
const (
	raiseIDsLockWait = 30 * time.Second
	raiseIDsBound    = 45 * time.Second
)

func lockEventIDs(ctx context.Context, tx pgx.Tx) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('dispatch-event-ids'))`); err != nil {
		return fmt.Errorf("lock the event id raise: %w", err)
	}
	return nil
}

// RaiseIDs raises the event sequence to the database's clock in milliseconds when it stands more
// than sixty seconds behind, before a process writes events. Raisers serialize on an advisory lock
// so none writes an older clock over a newer one, and event writers need not wait for the raise.
// It ends within raiseIDsBound. A caller whose raise failed writes no event.
func RaiseIDs(ctx context.Context, pool *store.Pool) error {
	return raiseIDs(ctx, pool, raiseIDsLockWait, raiseIDsBound)
}

func raiseIDs(ctx context.Context, pool *store.Pool, lockWait, bound time.Duration) error {
	ctx, cancel := clock.Real().WithTimeout(ctx, bound)
	defer cancel()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the event sequence raise: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, strconv.FormatInt(lockWait.Milliseconds(), 10)+"ms"); err != nil {
		return fmt.Errorf("bound the wait for the event id raise: %w", err)
	}
	if err := lockEventIDs(ctx, tx); err != nil {
		if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			return fmt.Errorf("waited %s for the lock of another event id raise: %w", lockWait, err)
		}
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
