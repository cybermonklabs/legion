package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const heldAdvisoryLockCount = `select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted`

// The lock registry's statement over keys goes onto a LockBatch, in a savepoint too, with the read
// that the keys guard as a statement of its own right behind it. Inside QueueStatementTimeout's
// bound, a wait for two owner keys in a savepoint answers before that read's callback runs, which
// reads both keys granted while its statement counts the two locks; the savepoint's rollback gives
// them back. Behind another transaction's hold of the second key, a wait under a bound of 300 ms
// fails SendBatch with SQLSTATE 57014, which is the answer's Err unchanged, and the read behind it
// never runs.
func TestAStatementOverKeysGoesOnALockBatch(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	ctx := testwait.Context(t)
	keys := advisorystore.OwnerLocks(advisorystore.Exclusive, []string{"issue:KEYS-1", "issue:KEYS-2"}).Keys()
	modes := []advisorystore.Mode{advisorystore.Exclusive, advisorystore.Exclusive}
	begin := func(t *testing.T) pgx.Tx {
		t.Helper()
		tx, err := s.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	// Not parallel: the cases share the test's store.
	t.Run("in a savepoint, before the read it guards", func(t *testing.T) {
		tx := begin(t)
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			t.Fatalf("begin a savepoint: %v", err)
		}
		batch := &LockBatch{}
		restore := QueueStatementTimeout(&batch.batch, time.Minute)
		answer := batch.QueueKeys(advisorystore.WaitKeys(keys, modes))
		restore()
		var seen []int
		var locked int
		batch.Queue(heldAdvisoryLockCount).QueryRow(func(row pgx.Row) error {
			seen = slices.Sorted(slices.Values(answer.Granted()))
			return row.Scan(&locked)
		})
		if err := SendBatch(ctx, savepoint, batch); err != nil {
			t.Fatalf("send the wait and the read behind it: %v", err)
		}
		if !slices.Equal(seen, []int{0, 1}) || locked != 2 {
			t.Errorf("the read behind the wait saw the grants %v beside %d locks, want [0 1] beside 2", seen, locked)
		}
		if err := savepoint.Rollback(ctx); err != nil {
			t.Fatalf("roll back the savepoint: %v", err)
		}
		if err := tx.QueryRow(ctx, heldAdvisoryLockCount).Scan(&locked); err != nil {
			t.Fatalf("count the locks: %v", err)
		}
		if locked != 0 {
			t.Errorf("after the savepoint's rollback the transaction holds %d locks, want none", locked)
		}
	})
	// Not parallel: the cases share the test's store.
	t.Run("cut by its bound", func(t *testing.T) {
		holder, tx := begin(t), begin(t)
		if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock("+keys[1].SQL+")", keys[1].Args...); err != nil {
			t.Fatalf("hold the second key: %v", err)
		}
		batch := &LockBatch{}
		restore := QueueStatementTimeout(&batch.batch, 300*time.Millisecond)
		answer := batch.QueueKeys(advisorystore.WaitKeys(keys, modes))
		restore()
		ran := false
		batch.Queue(`select 1`).Exec(func(pgconn.CommandTag) error {
			ran = true
			return nil
		})
		err := SendBatch(ctx, tx, batch)
		if !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
			t.Fatalf("the batch answered %v, want SQLSTATE %s at the wait's bound", err, pgerrcode.QueryCanceled)
		}
		if answer.Err() != err {
			t.Errorf("the answer's error is %v, want SendBatch's %v", answer.Err(), err)
		}
		if _, own := answer.Err().(*pgconn.PgError); !own {
			t.Errorf("the answer's error is a %T, want Postgres's own *pgconn.PgError, unchanged", answer.Err())
		}
		if got := slices.Sorted(slices.Values(answer.Listed())); !slices.Equal(got, []int{0, 1}) {
			t.Errorf("the wait listed %v, want both keys", answer.Listed())
		}
		if ran {
			t.Error("the read behind the failed wait ran")
		}
	})
}
