package store

import (
	"context"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAFailedLockInARunLeavesTheBoundInForceAfterItsSavepoint(t *testing.T) {
	t.Parallel()
	const lock = `select pg_advisory_xact_lock(hashtext('lock-run'), $1)`
	database := openTestStore(t)
	for i, row := range []struct {
		name, code string
		end        func(t *testing.T, holder pgx.Tx, waiter uint32)
	}{
		{name: "its lock_timeout ends it", code: pgerrcode.LockNotAvailable},
		{name: "a cancel ends it", code: pgerrcode.QueryCanceled, end: func(t *testing.T, holder pgx.Tx, waiter uint32) {
			testwait.Eventually(t, "the run's second lock to wait for its holder", func() bool {
				var waits bool
				if err := holder.QueryRow(testwait.ReadingContext(t), `select exists (select from pg_locks where pid = $1 and not granted)`, waiter).Scan(&waits); err != nil {
					t.Fatalf("read the waiter's locks: %v", err)
				}
				return waits
			})
			if _, err := holder.Exec(testwait.ReadingContext(t), `select pg_cancel_backend($1)`, waiter); err != nil {
				t.Fatalf("cancel the waiter: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder: %v", err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			first := 10 * i
			if _, err := holder.Exec(ctx, lock, first+2); err != nil {
				t.Fatalf("hold the run's second lock: %v", err)
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the run: %v", err)
			}
			t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
			if row.end == nil {
				if _, err := tx.Exec(ctx, `set local lock_timeout = '50ms'`); err != nil {
					t.Fatalf("bound the run's lock waits: %v", err)
				}
			}
			bound := func(when string) (read string) {
				if err := tx.QueryRow(ctx, `select current_setting('statement_timeout')`).Scan(&read); err != nil {
					t.Fatalf("read the statement_timeout %s: %v", when, err)
				}
				return read
			}
			before := bound("before the run")
			savepoint, err := tx.Begin(ctx)
			if err != nil {
				t.Fatalf("open the run's savepoint: %v", err)
			}
			batch := &LockBatch{}
			for key := first + 1; key <= first+3; key++ {
				QueueLockWait(batch, "", lock, key)
			}
			waiter, answered := tx.Conn().PgConn().PID(), make(chan error, 1)
			go func() { answered <- SendBatch(ctx, savepoint, batch) }()
			if row.end != nil {
				row.end(t, holder, waiter)
			}
			err = testwait.Receive(t, "the run to answer", answered)
			if state := ReadSQLState(err); !state.Is(row.code) {
				t.Fatalf("the run answered %v, want %s", err, row.code)
			}
			if err := savepoint.Rollback(ctx); err != nil {
				t.Fatalf("roll back to the savepoint: %v", err)
			}
			if after := bound("after the savepoint"); after != before {
				t.Errorf("statement_timeout = %s after the failed run's savepoint, want %s", after, before)
			}
		})
	}
}
