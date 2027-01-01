package events

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
)

// No id repeats after a restore only while Dispatch draws at most 500 ids in any one second, those
// of rolled-back transactions included. Above that rate, a new event can get the id of a lost one.
// Envoy's stream then drops it as a repeat for up to 72 hours, and an agent whose program still has
// that id on record does not show it, with no error.
//
// A draw cannot pass the new value unless 60,000 ids are drawn within that one statement.
const raiseIDsMargin = 60_000

// A raise that hangs keeps its lock, and a start sets no deadline of its own. So a raise bounds its
// wait for another raise, and all of itself: the connection, each answer of the server and the
// commit.
const (
	raiseIDsLockWait = 30 * time.Second
	raiseIDsBound    = 45 * time.Second
)

// HighestID answers the highest id in the event log, and 0 where it holds no event.
func HighestID(ctx context.Context, q store.Queryer) (highest int64, err error) {
	if err = q.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&highest); err != nil {
		return 0, fmt.Errorf("read the highest event id: %w", err)
	}
	return highest, nil
}

func pollRaiseLock(ctx context.Context, tx pgx.Tx, lockWait time.Duration) error {
	end := clock.Real().Now().Add(lockWait)
	pause := store.KeyPollFirstPause
	for {
		granted, err := advisorystore.TryEventIDsRaise().Try(ctx, tx)
		if err != nil {
			return fmt.Errorf("try the lock of the event id raise: %w", err)
		}
		if granted {
			return nil
		}
		left := end.Sub(clock.Real().Now())
		if left <= 0 {
			return fmt.Errorf("waited %s for the lock of another event id raise", lockWait)
		}
		if err := clock.Real().Sleep(ctx, min(pause, left)); err != nil {
			return fmt.Errorf("wait for the lock of another event id raise: %w", err)
		}
		pause = store.NextKeyPollPause(pause)
	}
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
	if err := pollRaiseLock(ctx, tx, lockWait); err != nil {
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
