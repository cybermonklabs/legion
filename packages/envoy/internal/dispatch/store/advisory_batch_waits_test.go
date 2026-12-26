package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // each row measures the database role's 200 ms bound against a held table.
func TestColdRegistryLiftPreparationUsesTheRealStorePoolRootAndSavepoint(t *testing.T) {
	database := openEmptyTestStore(t)
	ctx := t.Context()
	var databaseName string
	if err := database.Pool.QueryRow(ctx, "select current_database()").Scan(&databaseName); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, "create table registry_cold_wait (id int); insert into registry_cold_wait values (1)"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(databaseName, lockWaitRoleDefault)); err != nil {
		t.Fatal(err)
	}
	const ownBound = 300 * time.Millisecond
	for _, tc := range []struct {
		name    string
		shape   string
		bounded bool
	}{
		{name: "pool/default", shape: "pool"},
		{name: "root/default", shape: "root"},
		{name: "root/explicit bound", shape: "root", bounded: true},
		{name: "savepoint/default", shape: "savepoint"},
		{name: "savepoint/explicit bound", shape: "savepoint", bounded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(ctx, "lock table registry_cold_wait in access exclusive mode"); err != nil {
				t.Fatal(err)
			}
			config := database.Pool.Config()
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			opened, err := pgxpool.NewWithConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			pool := NewPool(opened)
			defer pool.Close()
			var sender interface {
				LockWaiter
				QueryRow(context.Context, string, ...any) pgx.Row
			} = pool
			var root, child pgx.Tx
			if tc.shape != "pool" {
				root, err = pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer root.Rollback(context.Background())
				if tc.bounded {
					if _, err := root.Exec(ctx, StatementTimeoutSetting(ownBound)); err != nil {
						t.Fatal(err)
					}
				}
				sender = root
				if tc.shape == "savepoint" {
					child, err = root.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer child.Rollback(context.Background())
					sender = child
				}
			}
			var pid uint32
			if err := sender.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
				t.Fatal(err)
			}
			var batch pgx.Batch
			restore := QueueLiftDefaultStatementTimeout(&batch)
			batch.Queue("select id from registry_cold_wait for update")
			restore()
			waited := make(chan error, 1)
			go func() { waited <- sender.SendBatch(ctx, &batch).Close() }()
			testwait.Until(t, "the cold prepare to queue behind the held table", func() (bool, bool) {
				select {
				case err := <-waited:
					t.Fatalf("the cold wait ended before it queued: %v", err)
				default:
				}
				queued := lockWaitQueued(t, holder, pid)
				return queued, queued
			})
			if tc.bounded {
				var pgErr *pgconn.PgError
				if err := testwait.Receive(t, "the explicit bound to end the cold prepare", waited); !errors.As(err, &pgErr) || pgErr.Code != "57014" {
					t.Fatalf("cold prepare returned %v, want 57014", err)
				}
				if child != nil {
					if err := RollbackAndRelease(ctx, child); err != nil {
						t.Fatal(err)
					}
					if err := root.QueryRow(ctx, "select 42").Scan(new(int)); err != nil {
						t.Fatalf("parent unusable after rollback of failed prepare: %v", err)
					}
					if got := lockWaitTimeoutIn(t, root); got != ownBound {
						t.Fatalf("parent statement_timeout = %s after rollback of failed prepare, want %s", got, ownBound)
					}
				}
				return
			}
			testwait.Span(t, lockWaitPastTheDefault, lockWaitSpanWhy)
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the cold wait to finish after the table release", waited); err != nil {
				t.Fatal(err)
			}
			var timeout int64
			if err := sender.QueryRow(ctx, "select setting::bigint from pg_settings where name = 'statement_timeout'").Scan(&timeout); err != nil {
				t.Fatal(err)
			}
			if time.Duration(timeout)*time.Millisecond != lockWaitRoleDefault {
				t.Fatalf("restored timeout %dms, want role default %s", timeout, lockWaitRoleDefault)
			}
		})
	}
}
