package asof_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A request that its client ends while a read at a cut runs keeps the read's pooled connection,
// on each way the decorator sends a read: a cursor, a row, a statement and a batch, each in a
// read-only transaction the decorator opens and rolls back itself, and a transaction the caller
// opens. The database answers the server's cancel with 57014, the rollback runs although the
// request's context has ended, the pool's next statement runs on the same backend, and the pool
// dials no connection.
//
//nolint:paralleltest // a cancel answered after store.AbortedStatementBound closes its connection, which the parallel tests' load could cause.
func TestAnAbortedReadAtACutKeepsItsPooledConnection(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	cut := mustCut(t, "2026-11-10T00:00:00Z")
	for _, row := range []struct {
		name string
		read func(ctx context.Context, pool *store.Pool, sql string) error
	}{
		{"a cursor", func(ctx context.Context, pool *store.Pool, sql string) error {
			rows, err := pool.Query(ctx, sql)
			if err != nil {
				return err
			}
			_, err = pgx.CollectRows(rows, pgx.RowToMap)
			return err
		}},
		{"a row", func(ctx context.Context, pool *store.Pool, sql string) error {
			var slept string
			var events int
			return pool.QueryRow(ctx, sql).Scan(&slept, &events)
		}},
		{"a statement", func(ctx context.Context, pool *store.Pool, sql string) error {
			_, err := pool.Exec(ctx, sql)
			return err
		}},
		{"a batch", func(ctx context.Context, pool *store.Pool, sql string) error {
			batch := &pgx.Batch{}
			batch.Queue(sql)
			return pool.SendBatch(ctx, batch).Close()
		}},
		{"a transaction", func(ctx context.Context, pool *store.Pool, sql string) error {
			return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, sql)
				return err
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			opened, err := pgxpool.NewWithConfig(ctx, database.Pool.Config())
			if err != nil {
				t.Fatalf("open the row's pool: %v", err)
			}
			pool := store.NewPool(opened, asof.Decorate)
			t.Cleanup(func() { testwait.Returns(t, "the row's pool to close", pool.Close) })
			if err := opened.Ping(ctx); err != nil {
				t.Fatalf("open the row's one connection: %v", err)
			}
			before := opened.Stat().NewConnsCount()

			marker := "aborted at a cut: " + row.name
			request := aborttest.Serve(t, func(ctx context.Context) error {
				return row.read(asof.WithCut(ctx, cut), pool, "/* "+marker+" */ select pg_sleep(30)::text, count(*) from events")
			})
			type reading struct {
				backend uint32
				early   bool
				err     error
			}
			running := testwait.Until(t, "the read at the cut to sleep in the database", func() (reading, bool) {
				if early, err := request.AnsweredEarly(); early {
					return reading{early: true, err: err}, true
				}
				var backend uint32
				err := database.Pool.QueryRow(ctx, `
					select pid from pg_stat_activity
					where datname = current_database() and wait_event = 'PgSleep' and strpos(query, $1) > 0`, marker).Scan(&backend)
				if errors.Is(err, pgx.ErrNoRows) {
					return reading{}, false
				}
				return reading{backend: backend, err: err}, true
			})
			if running.early || running.err != nil {
				t.Fatalf("waiting for the read at the cut: answered early %t, %v", running.early, running.err)
			}

			request.End()
			answer := request.Answer(t, "the aborted read")
			var refused *pgconn.PgError
			if !errors.As(answer, &refused) || refused.Code != pgerrcode.QueryCanceled {
				t.Errorf("the aborted read answered %v, want the 57014 of the server's cancel", answer)
			}
			var next uint32
			if err := opened.QueryRow(ctx, `select pg_backend_pid()`).Scan(&next); err != nil {
				t.Fatalf("run the pool's next statement: %v", err)
			}
			if dialed := opened.Stat().NewConnsCount() - before; dialed != 0 {
				t.Errorf("the pool dialed %d connections after the abort, want none", dialed)
			}
			if next != running.backend {
				t.Errorf("the next statement ran on backend %d, want %d, the one the abort kept", next, running.backend)
			}
		})
	}
}

//nolint:paralleltest // its rollback takes 1.5 s of the 3 s that store.AbortedStatementBound gives it, a wall-clock bound parallel tests' load could push past.
func TestAReadAtACutKeepsItsConnectionWhenItsRollbackTakesLongerThanASecond(t *testing.T) {
	config := storetest.Open(t).Pool.Config()
	config.MaxConns = 1
	slowed := aborttest.SlowRollbacks(t, config, 1500*time.Millisecond)
	opened, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open a pool of one connection: %v", err)
	}
	pool := store.NewPool(opened, asof.Decorate)
	t.Cleanup(func() { testwait.Returns(t, "the pool of one connection to close", pool.Close) })
	backendOf := func(what string) (backend uint32) {
		if err := opened.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&backend); err != nil {
			t.Fatalf("run the pool's %s statement: %v", what, err)
		}
		return backend
	}
	before := backendOf("first")
	var events int
	if err := pool.QueryRow(asof.WithCut(t.Context(), mustCut(t, "2026-11-10T00:00:00Z")), `select count(*) from events`).Scan(&events); err != nil {
		t.Fatalf("read at the cut: %v", err)
	}
	if slowed.Load() == 0 {
		t.Fatal("no rollback was held for longer than a second, so this test reads nothing")
	}
	if next := backendOf("next"); next != before {
		t.Errorf("the next statement ran on backend %d, want %d, the one the read at the cut ran on", next, before)
	}
}
