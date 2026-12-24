package pushstore

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

const lockWaitLogin = "push-lock-wait@example.test"

func seedLockWaitPerson(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `insert into people (email) values ($1)`, lockWaitLogin); err != nil {
		t.Fatalf("record the person whose row the subscription's lock waits on: %v", err)
	}
}

// The push waits' lock and a subscription write's lock on its person's row wait for their holder
// past the role's default statement_timeout and give their transaction back the bound in force
// before (store.ExecLockWait): the sender's comparison and an enrollment hold the waits' lock, and
// a subscription write holds the person's row, through their whole transactions.
//
//nolint:paralleltest // it runs every statement under the 200 ms role default storetest.RequireLockWaitsPastTheRolesDefault sets, a wall-clock bound parallel tests' load could push past.
func TestThePushLocksWaitPastTheRolesDefault(t *testing.T) {
	database := storetest.Open(t)
	seedLockWaitPerson(t, database)
	person := func(ctx context.Context, tx pgx.Tx) error { return lockPerson(ctx, tx, lockWaitLogin) }
	storetest.RequireLockWaitsPastTheRolesDefault(t, database, []storetest.LockWait{
		{Name: "the push waits (LockWaits)", Hold: LockWaits, Wait: LockWaits},
		{Name: "a subscription's person row (lockPerson)", Hold: person, Wait: person},
	})
}

//nolint:paralleltest // it runs each plain wait under the 200 ms role default storetest.SetRoleDefault sets, a wall-clock bound parallel tests' load could push past.
func TestThePushLocksSentWithAPlainExecAreCutAtTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedLockWaitPerson(t, database)
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	slow := storetest.Reopened(t, database, func(*pgxpool.Config) {})
	for _, row := range []struct {
		name  string
		hold  func(context.Context, pgx.Tx) error
		plain string
		args  []any
	}{
		{"the push waits", LockWaits, `select pg_advisory_xact_lock(hashtextextended('dispatch:push-waits', 0))`, nil},
		{"a subscription's person row", func(ctx context.Context, tx pgx.Tx) error { return lockPerson(ctx, tx, lockWaitLogin) },
			`select 1 from people where email = $1 for no key update`, []any{lockWaitLogin}},
	} {
		t.Run(row.name, func(t *testing.T) {
			acquire := func(who string, statements func(context.Context, pgx.Tx) error) *pgxpool.Conn {
				connection, err := slow.Pool.Acquire(ctx)
				if err != nil {
					t.Fatalf("take the %s's connection: %v", who, err)
				}
				t.Cleanup(connection.Release)
				testdb.Warm(t, connection, statements)
				return connection
			}
			holding := acquire("holder", row.hold)
			connection := acquire("waiter", func(ctx context.Context, tx pgx.Tx) error {
				storetest.StatementTimeoutIn(t, tx, "in the waiter's warm-up")
				_, err := tx.Exec(ctx, row.plain, row.args...)
				return err
			})
			holder, err := holding.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder's transaction: %v", err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if err := row.hold(ctx, holder); err != nil {
				t.Fatalf("hold the lock: %v", err)
			}
			waiter, err := connection.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the waiter's transaction: %v", err)
			}
			t.Cleanup(func() { _ = waiter.Rollback(context.Background()) })
			if before := storetest.StatementTimeoutIn(t, waiter, "in the waiter's transaction before the wait"); before != storetest.LockWaitRoleDefault {
				t.Fatalf("the waiter's transaction starts at statement_timeout %s, want the role's default %s", before, storetest.LockWaitRoleDefault)
			}
			_, err = waiter.Exec(ctx, row.plain, row.args...)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.QueryCanceled {
				t.Fatalf("a plain Exec of %s behind its holder answered %v, want SQLSTATE 57014 at the role's default of %s", row.name, err, storetest.LockWaitRoleDefault)
			}
		})
	}
}
