package embedqueue

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A counts transaction takes the counts lock embedded in one statement list behind the bound it
// sets of its own (countsTransaction, advisorystore.Take.Embed), so the lock waits under that
// bound: never under the role's default statement_timeout, and never with that default lifted.
// The fold, the recount or the fill ahead holds the lock through its whole transaction.
func TestTheCoverageCountsLockWaitsUnderItsTransactionsOwnBound(t *testing.T) {
	// Not parallel: each case gives the role a default statement_timeout in the test's database.
	database := storetest.Open(t)
	for _, tc := range []struct {
		name               string
		roleDefault, bound time.Duration
		// endsAtItsBound is a case whose bound is shorter than the role's default, so the holder
		// outlasts the bound.
		endsAtItsBound bool
	}{
		{name: "a bound past the role's default outlasts it", roleDefault: storetest.LockWaitRoleDefault, bound: 5 * time.Second},
		{name: "a bound short of the role's default ends the wait", roleDefault: 3 * time.Second, bound: 400 * time.Millisecond, endsAtItsBound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			storetest.SetRoleDefault(t, database, tc.roleDefault)
			counts := storetest.SingleConnection(t, database)
			holding := storetest.Reopened(t, database, func(*pgxpool.Config) {})
			holder, err := holding.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds the counts lock: %v", err)
			}
			testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
			if _, err := advisorystore.LockSearchCoverageCounts().Exec(ctx, holder); err != nil {
				t.Fatalf("hold the counts lock: %v", err)
			}
			var pid uint32
			if err := counts.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the counts transaction's backend: %v", err)
			}

			started := time.Now()
			answered := make(chan error, 1)
			go func() {
				answered <- countsTransaction(ctx, clock.Real(), started.Add(tc.bound), counts, true, func(pgx.Tx) error { return nil })
			}()
			if err, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
				t.Fatalf("the counts transaction answered %v before it queued behind the held counts lock", err)
			}
			if !tc.endsAtItsBound {
				time.Sleep(storetest.LockWaitPastTheDefault)
				if err := holder.Commit(ctx); err != nil {
					t.Fatalf("let the counts lock go: %v", err)
				}
				if err := testwait.Receive(t, "the counts transaction to commit once the lock was let go", answered); err != nil {
					t.Fatalf("the counts transaction answered %v after waiting %s past the role's default of %s under its own bound of %s, want nil",
						err, storetest.LockWaitPastTheDefault, tc.roleDefault, tc.bound)
				}
				return
			}
			// A wait its own bound did not end waits for the holder, which lets the lock go only at
			// the end of the test.
			select {
			case err = <-answered:
			case <-time.After(2 * tc.roleDefault):
				t.Fatalf("the counts transaction still waits behind the held lock after %s, want SQLSTATE 57014 at its own bound of %s", time.Since(started), tc.bound)
			}
			waited := time.Since(started)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "57014" {
				t.Fatalf("the counts transaction answered %v after %s behind the held lock, want SQLSTATE 57014 at its own bound of %s", err, waited, tc.bound)
			}
			if waited < tc.bound || waited >= tc.roleDefault {
				t.Fatalf("the counts transaction's wait ended after %s, want at its own bound of %s, before the role's default of %s", waited, tc.bound, tc.roleDefault)
			}
		})
	}
}
