package events

import (
	"context"
	"fmt"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const raiseIDsTries = 5

// RaiseIDs raises the event sequence to the database's clock in milliseconds before this process
// writes events. It returns the error of its last try where a writer held the sequence through
// each of them: that writer may not have raised it, so a caller that went on could repeat an id.
func RaiseIDs(ctx context.Context, pool *store.Pool) error {
	for try := 1; ; try++ {
		err := raiseIDs(ctx, pool)
		if err == nil || try == raiseIDsTries || !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			return err
		}
	}
}

// raiseIDs's sequence lock waits for earlier draws and blocks new draws until commit.
func raiseIDs(ctx context.Context, pool *store.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the event sequence raise: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `set local lock_timeout = '1s'`); err != nil {
		return fmt.Errorf("bound the event sequence lock wait: %w", err)
	}
	if _, err := tx.Exec(ctx, `alter sequence public.events_id_seq cache 1`); err != nil {
		return fmt.Errorf("lock the event sequence: %w", err)
	}
	if _, err := tx.Exec(ctx, `select setval('public.events_id_seq', c.millis, true)
		from public.events_id_seq, (select (extract(epoch from clock_timestamp()) * 1000)::bigint as millis) c
		where last_value < c.millis`); err != nil {
		return fmt.Errorf("raise event ids to the database clock: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the event sequence raise: %w", err)
	}
	return nil
}
