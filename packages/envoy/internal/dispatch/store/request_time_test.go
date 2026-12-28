package store

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func captureRequestLines(t *testing.T) *logtest.Buffer {
	t.Helper()
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	return logged
}

func serveLogged(handle http.HandlerFunc) {
	accesslog.Handler("/r", handle, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
}

func requestTimingsOf(t *testing.T, logged *logtest.Buffer) [4]int64 {
	t.Helper()
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 1 {
		t.Fatalf("want one access-log line, got %d:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	return accesslogtest.Timings(t, lines[0])
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestARequestsLineCountsEveryStatementItRanAndTheirTime(t *testing.T) {
	database := openEmptyTestStore(t)
	logged := captureRequestLines(t)
	serveLogged(func(_ http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		must := func(what string, err error) {
			if err != nil {
				t.Errorf("%s: %v", what, err)
			}
		}
		_, err := database.Pool.Exec(ctx, `select pg_sleep(0.02)`)
		must("sleep 20 ms", err)

		rows, err := database.Pool.Query(ctx, `select generate_series(1, 3)`)
		must("query three rows", err)
		if err == nil {
			_, err = pgx.CollectRows(rows, pgx.RowTo[int])
			must("read three rows", err)
		}

		var answer int
		must("read one row", database.Pool.QueryRow(ctx, `select $1::int + 1`, 41).Scan(&answer))

		batch := &pgx.Batch{}
		batch.Queue(`select 1`)
		batch.Queue(`select 2`)
		batch.Queue(`select pg_sleep(0.02)`)
		results := database.Pool.SendBatch(ctx, batch)
		for range batch.Len() {
			_, err := results.Exec()
			must("run a batch's query", err)
		}
		must("close the batch", results.Close())

		tx, err := database.Pool.Begin(ctx)
		must("begin", err)
		if err == nil {
			_, err = tx.Exec(ctx, `select 1`)
			must("run a statement in the transaction", err)
			must("commit", tx.Commit(ctx))
		}

		tx, err = database.Pool.Begin(ctx)
		must("begin a transaction for a failed batch", err)
		if err == nil {
			const invalidSQL = `select request_time_missing_column`
			failed := NewWriteBatch(ctx)
			failed.Queue("read a missing column", invalidSQL)
			err := failed.Send(ctx, tx)
			var preprocessing pgx.ErrPreprocessingBatch
			if !errors.As(err, &preprocessing) || preprocessing.SQL() != invalidSQL {
				t.Errorf("failed batch error = %v, want preparation failure for %q", err, invalidSQL)
			}
			var postgres *pgconn.PgError
			if !errors.As(err, &postgres) || postgres.Code != pgerrcode.UndefinedColumn {
				t.Errorf("failed batch error = %v, want the raw undefined-column PgError", err)
			}
			must("roll back the failed batch's transaction", tx.Rollback(ctx))
		}

		sleep := func(ctx context.Context) error {
			_, err := database.Pool.Exec(ctx, `select pg_sleep(0.05)`)
			return err
		}
		must("sleep 50 ms twice side by side", poolguard.ReadSideBySide(ctx, sleep, sleep))

		conn, err := database.Pool.Acquire(ctx)
		must("take a connection for a session-level lock", err)
		if err == nil {
			must("wait for a session-level lock in a batch of two traced statements", ExecSessionLockWait(ctx, conn, `select pg_catalog.pg_advisory_lock(41004)`))
			_, err = conn.Exec(ctx, `select pg_catalog.pg_advisory_unlock(41004)`)
			must("free the session-level lock", err)
			conn.Release()
		}

		_, err = database.Pool.Exec(context.Background(), `select 1`)
		must("run a statement on a background context", err)
		_, err = database.Pool.Exec(accesslog.Detached(ctx), `select 1`)
		must("run a statement on a detached context", err)
	})
	read := requestTimingsOf(t, logged)
	if dbMS := read[0]; dbMS < 140 {
		t.Errorf("db_ms = %d, want at least 140: two statements of 20 ms and two of 50 ms side by side", dbMS)
	}
	if dbCalls := read[1]; dbCalls != 17 {
		t.Errorf("db_calls = %d, want the 14 original statements plus begin, one failed batch statement and rollback, each counted once", dbCalls)
	}
	if rosterWaitMS := read[3]; rosterWaitMS != 0 {
		t.Errorf("roster_wait_ms = %d, want 0 for a request that read no roster", rosterWaitMS)
	}
}

type requestAcquires chan<- struct{}

func (requestAcquires) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (requestAcquires) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (acquires requestAcquires) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if accesslog.TimingOf(ctx) != nil {
		select {
		case acquires <- struct{}{}:
		default:
		}
	}
	return ctx
}

func (requestAcquires) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestARequestsLineCountsItsWaitForAPooledConnection(t *testing.T) {
	const held = 30 * time.Millisecond
	opened := openEmptyTestStore(t)
	config := opened.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	waiting := make(chan struct{}, 1)
	config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, requestAcquires(waiting))
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool of one connection: %v", err)
	}
	t.Cleanup(pool.Close)
	database := &Store{Pool: NewPool(pool)}
	holder, err := database.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("hold the pool's one connection: %v", err)
	}
	giveBack := sync.OnceFunc(holder.Release)
	t.Cleanup(giveBack)
	logged := captureRequestLines(t)

	served := make(chan struct{})
	go func() {
		defer close(served)
		serveLogged(func(_ http.ResponseWriter, r *http.Request) {
			if _, err := database.Pool.Exec(r.Context(), `select 1`); err != nil {
				t.Errorf("run the request's statement: %v", err)
			}
		})
	}()
	testwait.Receive[struct{}](t, "the request to begin waiting for the pool's one connection", waiting)
	testwait.Pause(held)
	giveBack()
	testwait.Receive[struct{}](t, "the request to be served", served)

	read := requestTimingsOf(t, logged)
	if dbWaitMS := read[2]; dbWaitMS < held.Milliseconds() {
		t.Errorf("db_wait_ms = %d, want at least the %d ms the other caller held the pool's one connection", dbWaitMS, held.Milliseconds())
	}
	if dbCalls := read[1]; dbCalls != 1 {
		t.Errorf("db_calls = %d, want the request's one statement", dbCalls)
	}
}
