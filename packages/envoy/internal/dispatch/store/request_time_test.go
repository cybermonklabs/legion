package store

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	t.Cleanup(accesslog.SetOutput(logged))
	return logged
}

func serveLogged(handle http.HandlerFunc) {
	accesslog.HandlerOn("/r", handle, nil, nil, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r", nil))
}

func requestTimingsOf(t *testing.T, logged *logtest.Buffer) [4]int64 {
	t.Helper()
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 1 {
		t.Fatalf("want one access-log line, got %d:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	return accesslogtest.Timings(t, lines[0])
}

//nolint:paralleltest // it sets the process-wide accesslog.SetOutput.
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
			must("wait for a session-level lock in a batch of two traced statements", ExecSessionLockWait(ctx, conn.Conn(), `select pg_catalog.pg_advisory_lock(41004)`))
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

//nolint:paralleltest // it sets the process-wide accesslog.SetOutput.
func TestASnapshotsAccessTimeCountsTheSettingOfItsRights(t *testing.T) {
	_, request := openRequestProbe(t)
	logged := captureRequestLines(t)
	serveLogged(func(_ http.ResponseWriter, r *http.Request) {
		ctx := WithViewerSource(r.Context(), func(context.Context) (*PreparedViewer, error) { return Prepare(Viewer{}) })
		ctx = WithTransactionViewerSource(ctx, func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			prepared, err := Prepare(Viewer{Sees: []string{"PUB"}})
			return ctx, prepared, err
		})
		tx, err := request.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Errorf("open a snapshot: %v", err)
			return
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Errorf("end the snapshot: %v", err)
		}
	})
	lines := accesslogtest.Lines(logged.String())
	if len(lines) != 1 {
		t.Fatalf("want one access-log line, got %d:\n%s", len(lines), logged.String())
	}
	if spent := accesslogtest.Field(lines[0], "access_check_ns"); spent == "" || spent == "0" {
		t.Errorf("a snapshot whose grant read records no time logs no access time for the setting of its rights: %s", lines[0])
	}
}

//nolint:paralleltest // it sets the process-wide accesslog.SetOutput.
func TestARequestChargesATimedSpanOnceWithinItsMeasuredDuration(t *testing.T) {
	logged := captureRequestLines(t)
	var earliest, latest time.Duration
	serveLogged(func(_ http.ResponseWriter, r *http.Request) {
		started := time.Now().Add(-time.Hour)
		ctx := &timedSpan{
			Context:    r.Context(),
			timing:     accesslog.TimingOf(r.Context()),
			started:    started,
			statements: 3,
		}
		earliest = time.Since(started)
		timer := requestTimer{}
		timer.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})
		timer.TraceBatchEnd(ctx, nil, pgx.TraceBatchEndData{})
		latest = time.Since(started)
	})
	read := requestTimingsOf(t, logged)
	if read[0] < earliest.Milliseconds() || read[0] > latest.Milliseconds() {
		t.Errorf("db_ms = %d, want one measured span between %d and %d ms", read[0], earliest.Milliseconds(), latest.Milliseconds())
	}
	if read[1] != 3 {
		t.Errorf("db_calls = %d, want the span's 3 statements once", read[1])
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

//nolint:paralleltest // it sets the process-wide accesslog.SetOutput.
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

	var shared *accesslog.SharedWait
	joined := time.Now()
	served := make(chan struct{})
	go func() {
		defer close(served)
		serveLogged(func(_ http.ResponseWriter, r *http.Request) {
			ctx, wait := accesslog.ShareWait(r.Context())
			shared = wait
			if _, err := database.Pool.Exec(ctx, `select 1`); err != nil {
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
	serveLogged(func(_ http.ResponseWriter, r *http.Request) {
		accesslog.JoinWait(r.Context(), joined, time.Now().Add(time.Hour), shared)
	})
	for _, line := range accesslogtest.Lines(logged.String()) {
		if first, err := strconv.ParseInt(accesslogtest.Field(line, "db_first_wait_ms"), 10, 64); err != nil || first < held.Milliseconds() || first >= time.Hour.Milliseconds()/2 {
			t.Errorf("the line %q has not the first wait, of at least %v and until the connection came (%v)", line, held, err)
		}
	}
}

func TestADocumentsOwnPoolsAndGitHubsGiveNoFirstWait(t *testing.T) {
	t.Parallel()
	pool := openEmptyTestStore(t).Pool
	bulk := func() (*pgxpool.Pool, error) { return pool.githubGraphQLPool(true) }
	targeted := func() (*pgxpool.Pool, error) { return pool.githubGraphQLPool(false) }
	if !boundHoldsOn(pool.pool) {
		t.Error("the shared pool gives no first wait")
	}
	for _, row := range []struct {
		name string
		open func() (*pgxpool.Pool, error)
		want bool
	}{
		{"rooms", pool.Rooms, false},
		{"document checks", pool.DocumentChecks, false},
		{"room appends", pool.RoomAppends, false},
		{"GitHub's bulk calls", bulk, false},
		{"GitHub's targeted calls", targeted, false},
		{"horizon", pool.Horizon, true},
	} {
		opened, err := row.open()
		if err != nil {
			t.Fatalf("open the pool of %s: %v", row.name, err)
		}
		if got := boundHoldsOn(opened); got != row.want {
			t.Errorf("a wait on the pool of %s is a first wait: %t, want %t", row.name, got, row.want)
		}
	}
}

type refusedTimedBatch struct {
	err error
}

func (r refusedTimedBatch) RewriteQuery(context.Context, *pgx.Conn, string, []any) (string, []any, error) {
	return "", nil, r.err
}

//nolint:paralleltest // it sets the process-wide accesslog.SetOutput.
func TestARequestCountsAPreSendBatchFailureOnce(t *testing.T) {
	for _, row := range []struct {
		name  string
		close bool
		calls int64
	}{
		{name: "opening", calls: 2},
		{name: "closing", close: true, calls: 5},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
				config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
				config.ConnConfig.Tracer = withRequestTime(config.ConnConfig.Tracer)
			})
			before := snapshotBackendPID(t, database.Pool)
			logged := captureRequestLines(t)
			refused := errors.New("batch rewrite refused")
			callbackRan := false
			serveLogged(func(_ http.ResponseWriter, r *http.Request) {
				ctx := poolguard.WithTransactionTracking(r.Context())
				failed := &pgx.Batch{}
				failed.Queue("select 1", refusedTimedBatch{err: refused}).Exec(func(pgconn.CommandTag) error {
					callbackRan = true
					return nil
				})
				var err error
				if row.close {
					first := &pgx.Batch{}
					first.Queue("select 1")
					var snapshot *ReadSnapshot
					snapshot, err = database.Pool.ReadSnapshot(ctx, first)
					if err != nil {
						t.Fatalf("open the snapshot: %v", err)
					}
					err = snapshot.Commit(ctx, failed)
				} else {
					_, err = database.Pool.ReadSnapshot(ctx, failed)
				}
				if !errors.Is(err, refused) {
					t.Errorf("failed batch: %v, want its rewrite refusal", err)
				}
				if poolguard.HoldsPooledConnection(ctx) {
					t.Error("the failed batch retained its connection hold")
				}
			})
			if callbackRan {
				t.Error("the failed batch ran its queued callback")
			}
			if got := requestTimingsOf(t, logged)[1]; got != row.calls {
				t.Errorf("db_calls = %d, want %d for the opening, failed batch and any rollback", got, row.calls)
			}
			if got := database.Pool.Stat().AcquiredConns(); got != 0 {
				t.Errorf("the failed batch retained %d pooled connections", got)
			}
			if after := snapshotBackendPID(t, database.Pool); after != before {
				t.Errorf("the next read used backend %d, want the released backend %d", after, before)
			}
		})
	}
}
