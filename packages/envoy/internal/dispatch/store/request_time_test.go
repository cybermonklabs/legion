package store

import (
	"context"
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
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/poolguard"
)

// captureRequestLines sends the default logger's lines to a buffer for the test's lifetime, as
// cmd/dispatch's text handler writes them.
func captureRequestLines(t *testing.T) *logtest.Buffer {
	t.Helper()
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	return logged
}

// serveLogged serves one request to handle through an access-log line (accesslog.Handler).
func serveLogged(handle http.HandlerFunc) {
	accesslog.Handler("/r", handle).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
}

// requestTimingsOf is the four timings of the one access-log line logged holds, in the line's
// order: db_ms, db_calls, db_wait_ms and roster_wait_ms.
func requestTimingsOf(t *testing.T, logged *logtest.Buffer) [4]int64 {
	t.Helper()
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 1 {
		t.Fatalf("want one access-log line, got %d:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	return accesslogtest.Timings(t, lines[0])
}

// A request's line counts every statement the request ran on its own context, each from its send
// to its end: one sent alone, a query whose rows it read, one row read, a batch of three, a
// transaction's begin, statement and commit, and two reads side by side, eleven in all. The one
// sent alone and the batch each sleep 20 ms in the database, and the two side by side 50 ms each,
// so db_ms is at least 140 however fast the machine is: each of the two concurrent reads adds its
// own time. A statement on a context that carries no line, a background one or one detached from
// the line, counts nowhere, and a request that reads no roster has a roster_wait_ms of 0.
func TestARequestsLineCountsEveryStatementItRanAndTheirTime(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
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

		sleep := func(ctx context.Context) error {
			_, err := database.Pool.Exec(ctx, `select pg_sleep(0.05)`)
			return err
		}
		must("sleep 50 ms twice side by side", poolguard.ReadSideBySide(ctx, sleep, sleep))

		_, err = database.Pool.Exec(context.Background(), `select 1`)
		must("run a statement on a background context", err)
		_, err = database.Pool.Exec(accesslog.Detached(ctx), `select 1`)
		must("run a statement on a detached context", err)
	})
	read := requestTimingsOf(t, logged)
	if dbMS := read[0]; dbMS < 140 {
		t.Errorf("db_ms = %d, want at least 140: two statements of 20 ms and two of 50 ms side by side", dbMS)
	}
	if dbCalls := read[1]; dbCalls != 11 {
		t.Errorf("db_calls = %d, want the 11 statements the request ran on its own context", dbCalls)
	}
	if rosterWaitMS := read[3]; rosterWaitMS != 0 {
		t.Errorf("roster_wait_ms = %d, want 0 for a request that read no roster", rosterWaitMS)
	}
}

// requestAcquires is a pool tracer that sends on its channel when an acquire on a request's
// context begins. Installed after the store's own tracer, it sends once requestTimer has started
// timing that wait.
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

// A request's line counts its wait for a pooled connection as db_wait_ms. On a pool of one
// connection that another caller holds, the request waits until that caller gives it back, which
// it does 30 ms after the request began to wait, as a tracer of the test's own, run after the
// store's, reports; so db_wait_ms is at least 30, and the request's one statement is its db_calls.
// The other caller's acquire, on a context that carries no line, counts nowhere.
func TestARequestsLineCountsItsWaitForAPooledConnection(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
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
	// Given back before the pool's close, which waits for every connection in use, should the
	// test stop before it gives it back itself.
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

// A pipeline at a cut prepares each statement Bind changes before its batch (Pipeline), and the
// prepare is that statement's time on the request's line. The test holds issues in access
// exclusive mode, so the prepare of a read of issues waits behind it. Where the prepare answers,
// the test lets the hold go held after the prepare's backend queued behind it, so db_ms is at
// least held however fast the machine is, and the calls are the begin, the statement, which the
// batch counts, and the rollback. Where a statement_timeout of timeout ends the prepare, the hold
// outlasts it and the batch is never sent, so the prepare is its statement's call: db_ms is at
// least timeout, and the calls are the begin, the setting, the prepare and the rollback.
func TestARequestsLineCountsThePrepareOfAPipelineAtACut(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	database := openTestStore(t)
	const held, timeout = 50 * time.Millisecond, 200 * time.Millisecond
	for _, row := range []struct {
		name    string
		setting string
		ends    bool
		dbMS    time.Duration
		calls   int64
	}{
		{name: "a prepare that answered", dbMS: held, calls: 3},
		{name: "a prepare its statement_timeout ended", setting: StatementTimeoutSetting(timeout), ends: true, dbMS: timeout, calls: 4},
	} {
		t.Run(row.name, func(t *testing.T) {
			holder, err := database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatalf("begin the transaction that holds issues: %v", err)
			}
			letGo := sync.OnceFunc(func() { _ = holder.Rollback(context.Background()) })
			t.Cleanup(letGo)
			if _, err := holder.Exec(context.Background(), "lock table issues in access exclusive mode"); err != nil {
				t.Fatalf("hold issues: %v", err)
			}
			holderPID := holder.Conn().PgConn().PID()
			logged := captureRequestLines(t)
			served := make(chan struct{})
			go func() {
				defer close(served)
				serveLogged(func(_ http.ResponseWriter, r *http.Request) {
					atCut := asof.WithCut(r.Context(), asof.CutAt(time.Now()))
					tx, err := database.Pool.Begin(atCut)
					if err != nil {
						t.Errorf("begin at the cut: %v", err)
						return
					}
					defer func() { _ = tx.Rollback(atCut) }()
					if row.setting != "" {
						if _, err := tx.Exec(atCut, row.setting); err != nil {
							t.Errorf("set the statement's timeout: %v", err)
							return
						}
					}
					var count int
					batch := &pgx.Batch{}
					batch.Queue(`select count(*) from issues`).QueryRow(func(row pgx.Row) error { return row.Scan(&count) })
					err = Pipeline(atCut, tx, batch)
					if ended := ReadSQLState(err).Is(pgerrcode.QueryCanceled); ended != row.ends || (!row.ends && err != nil) {
						t.Errorf("Pipeline = %v, want its statement_timeout's 57014: %t", err, row.ends)
					}
				})
			}()
			if !row.ends {
				testwait.Until(t, "the prepare to queue behind the hold on issues", func() (bool, bool) {
					var queued bool
					err := database.Pool.QueryRow(context.Background(), `select exists (select 1 from pg_stat_activity
						where datname = current_database() and `+lockwaittest.Waiting+` and $1 = any(pg_blocking_pids(pid)))`, int32(holderPID)).Scan(&queued)
					return queued, err == nil && queued
				})
				testwait.Pause(held)
				letGo()
			}
			testwait.Receive(t, "the request to be served", served)
			letGo()

			read := requestTimingsOf(t, logged)
			if dbMS := read[0]; dbMS < row.dbMS.Milliseconds() {
				t.Errorf("db_ms = %d, want at least the %d ms the prepare waited behind the hold on issues", dbMS, row.dbMS.Milliseconds())
			}
			if dbCalls := read[1]; dbCalls != row.calls {
				t.Errorf("db_calls = %d, want %d", dbCalls, row.calls)
			}
		})
	}
}

// A batch whose description fails before it runs is one batch on the request's line, though pgx
// ends it twice (requestTimer): a batch of two whose second statement names no column counts two
// calls.
func TestARequestsLineCountsABatchWhoseDescriptionFailedOnce(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	database := openEmptyTestStore(t)
	logged := captureRequestLines(t)
	serveLogged(func(_ http.ResponseWriter, r *http.Request) {
		batch := &pgx.Batch{}
		batch.Queue(`select 1`)
		batch.Queue(`select no_such_column`)
		if err := database.Pool.SendBatch(r.Context(), batch).Close(); !ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
			t.Errorf("the batch answered %v, want the description's 42703", err)
		}
	})
	if dbCalls := requestTimingsOf(t, logged)[1]; dbCalls != 2 {
		t.Errorf("db_calls = %d, want the batch's two statements once", dbCalls)
	}
}
