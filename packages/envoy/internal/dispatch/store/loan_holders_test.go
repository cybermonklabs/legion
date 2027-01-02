package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

func TestEachHolderOfALentConnectionGivesItBackAsNew(t *testing.T) {
	t.Parallel()
	nothing := func(*pgxpool.Conn) error { return nil }
	for name, holder := range map[string]struct {
		elsewhere int64
		hold      func(ctx context.Context, s *Store) error
		want      error
	}{
		"a session key": {hold: func(ctx context.Context, s *Store) error {
			return s.withSessionKey(ctx, advisorystore.LockMigration(), migrationLockKey, migrationLockName, func(context.Context, *pgxpool.Conn) error { return nil })
		}},
		"a session key, after its holder's context ended": {hold: func(ctx context.Context, s *Store) error {
			ctx, end := context.WithCancel(ctx)
			defer end()
			return s.withSessionKey(ctx, advisorystore.LockMigration(), migrationLockKey, migrationLockName, func(context.Context, *pgxpool.Conn) error {
				end()
				return nil
			})
		}},
		"the partition key": {hold: func(ctx context.Context, s *Store) error {
			return withTextTreePartitionKeyHeld(ctx, s.Pool, nothing)
		}},
		"the partition key, held by another session": {elsewhere: TextTreePartitionLockKey, hold: func(ctx context.Context, s *Store) error {
			return withTextTreePartitionKeyHeld(ctx, s.Pool, nothing)
		}, want: ErrTextTreePartitionRepairBusy},
		"an index build's key, held by another session": {elsewhere: IndexRetirementLockKey, hold: func(ctx context.Context, s *Store) error {
			_, err := s.acquireIndexBuildSession(ctx, s.Pool, IndexRetirementLockKey, ErrIndexRetirementHeld)
			return err
		}, want: ErrIndexRetirementHeld},
		"a detach": {hold: func(ctx context.Context, s *Store) error {
			return detachTextTreePartition(ctx, s.Pool, "text_trees_v12", detachConcurrently)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := openTestStore(t)
			ensure(t, database, 12)
			if holder.elsewhere != 0 {
				if _, err := connectForTest(t, ctx, database).Exec(ctx, `select pg_advisory_lock($1)`, holder.elsewhere); err != nil {
					t.Fatal(err)
				}
			}
			pool := otherProcessPool(t, database, 1)
			backend := func() (pid int) {
				t.Helper()
				if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					return tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid)
				}); err != nil {
					t.Fatal(err)
				}
				return pid
			}
			before, dialed := backend(), pool.Stat().NewConnsCount()
			if err := holder.hold(ctx, &Store{Pool: pool}); !errors.Is(err, holder.want) {
				t.Fatalf("the holder answered %v, want %v", err, holder.want)
			}
			if after, dials := backend(), pool.Stat().NewConnsCount(); after != before || dials != dialed {
				t.Errorf("the next begin runs on backend %d after %d dials, want %d after %d", after, dials, before, dialed)
			}
		})
	}
}

type failedTimeoutReset struct{ failed bool }

func (f *failedTimeoutReset) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL != `reset statement_timeout` {
		return ctx
	}
	f.failed = true
	failed, cancel := context.WithCancel(ctx)
	cancel()
	return failed
}

func (*failedTimeoutReset) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestNoTransactionRunsUnderTheTimeoutsOfADetachWhoseResetFailed(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	ensure(t, database, 12)
	reset := &failedTimeoutReset{}
	pool := tracedProcessPool(t, database, 1, reset)
	timeouts := func() (both string) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select current_setting('statement_timeout') || ' ' || current_setting('lock_timeout')`).Scan(&both)
		}); err != nil {
			t.Fatal(err)
		}
		return both
	}
	fresh := timeouts()
	if err := detachTextTreePartition(ctx, pool, "text_trees_v12", detachConcurrently); err == nil || !reset.failed {
		t.Fatalf("the detach answered %v, its reset failed: %t; want the failure of its reset", err, reset.failed)
	}
	if after := timeouts(); after != fresh {
		t.Errorf("the next transaction runs under the timeouts %s, want %s", after, fresh)
	}
}
