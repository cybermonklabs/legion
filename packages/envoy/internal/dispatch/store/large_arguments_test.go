package store

import (
	"context"
	"runtime"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	twoTexts     = "select length($1::text) + length($2::text) + $3::int"
	textAndArray = "select length($1::text) + cardinality($2::text[]) + $3::int"
)

func oneText(text string) any { return text }

func pointersToTexts(text string) any { return []*string{&text, nil} }

type largeArgumentRow struct {
	name      string
	statement string
	argument  func(text string) any
	last      any
	run       statementRun
	fails     bool
}

var largeArgumentRows = []largeArgumentRow{
	{name: "a string", statement: twoTexts, argument: oneText, last: 0, run: runAlone},
	{name: "a string before an argument that does not encode", statement: twoTexts, argument: oneText, last: struct{}{}, run: runAlone, fails: true},
	{name: "a slice of pointers to strings", statement: textAndArray, argument: pointersToTexts, last: 0, run: runAlone},
	{name: "a slice of pointers to strings, last in a batch", statement: textAndArray, argument: pointersToTexts, last: 0, run: runInABatch},
	{name: "a slice of pointers to strings, last in a one-trip batch", statement: textAndArray, argument: pointersToTexts, last: 0, run: runInOneTrip},
	{name: "a slice of pointers to strings, last in a transaction's one-trip batch", statement: textAndArray, argument: pointersToTexts, last: 0, run: runInOneTripOfATransaction},
}

//nolint:paralleltest // it holds the process's live heap (liveHeap, runtime.ReadMemStats) to 2 MiB of growth, which the parallel tests' allocations would move.
func TestAReleasedConnectionKeepsNoLargeArguments(t *testing.T) {
	for _, row := range largeArgumentRows {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			pool, err := openTestStore(t).Pool.healthPool()
			if err != nil {
				t.Fatalf("open the health probe's pool: %v", err)
			}
			if size := pool.Config().MaxConns; size != 1 {
				t.Fatalf("the health probe's pool holds %d connections, want the one this test reads", size)
			}
			if err := row.run(ctx, pool, row.statement, "a", row.argument("b"), 0); err != nil {
				t.Fatalf("run the statement with small arguments: %v", err)
			}
			made := pool.Stat().NewConnsCount()

			before := liveHeap()
			runWithLargeArgument(ctx, t, pool, row)
			after := liveHeap()

			if stat := pool.Stat(); stat.IdleConns() != 1 || stat.NewConnsCount() != made {
				t.Fatalf("after the release the pool holds %d idle connections and made %d new ones, want its one connection kept",
					stat.IdleConns(), stat.NewConnsCount()-made)
			}
			if grown := int64(after) - int64(before); grown > 2<<20 {
				t.Fatalf("the live heap is %.1f MiB above its level before the statement once its connection is back in the pool, want within 2 MiB",
					float64(grown)/(1<<20))
			}
		})
	}
}

//nolint:paralleltest // it captures the default logger used by argumentReleaser.
func TestAnAbortMarkedReleaseOverwritesNoLargeArguments(t *testing.T) {
	database := openTestStore(t)
	watch := database.Pool
	ctx := context.Background()
	gate, err := watch.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the large statement's gate: %v", err)
	}
	defer func() { _ = gate.Rollback(ctx) }()
	if _, err := gate.Exec(ctx, `select pg_catalog.pg_advisory_xact_lock(7287001::bigint)`); err != nil {
		t.Fatalf("hold the large statement's gate: %v", err)
	}
	if _, err := watch.Exec(ctx, `
		create schema lockshadow;
		create function lockshadow.cardinality(anyarray) returns integer language plpgsql as $$
		begin
			perform pg_catalog.pg_sleep(30);
			return pg_catalog.cardinality($1);
		end
		$$`); err != nil {
		t.Fatalf("hold argument overwrites until the late cancel: %v", err)
	}
	proxy := aborttest.NewCancelProxy(t, database.Pool.Config().ConnConfig, aborttest.CloseCancelAtOnce, nil, AbortedStatementBound)
	pool := abortPool(t, database, func(config *pgxpool.Config) {
		proxy.Carries(1)(config)
		config.ConnConfig.RuntimeParams["search_path"] = "public, lockshadow, pg_catalog"
	})
	warmConnections(t, pool.pool, 1)
	before := pool.pool.Stat().NewConnsCount()
	logs := captureLogs(t)
	const marker = "abort with large arguments"
	var next uint32
	request := aborttest.Serve(t, func(ctx context.Context) error {
		conn, err := pool.pool.Acquire(ctx)
		if err != nil {
			return err
		}
		_, err = conn.Exec(ctx, "select length($1::text), pg_advisory_xact_lock(7287001::bigint) /* "+marker+" */",
			pgx.QueryExecModeExec, strings.Repeat("x", largeArgumentBytes+1))
		conn.Release()
		if err != nil {
			return err
		}
		return pool.pool.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&next)
	})
	backend := awaitRunning(t, watch, marker, true, 1, request)[0]
	request.End()
	held := testwait.Receive(t, "the large statement's held cancel", proxy.Held)
	if held.PID != backend {
		t.Fatalf("the proxy holds a cancel for backend %d, want %d", held.PID, backend)
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatalf("release the large statement's gate: %v", err)
	}
	aborttest.ForwardDuringRelease(t, watch, proxy, held, "select cardinality(array[")
	if err := request.Answer(t, "the large statement's release"); err != nil {
		t.Fatalf("the statement or replacement acquire answered %v, want no error", err)
	}
	aborttest.RequireBackendGone(t, watch, backend)
	if lines := logs.Lines("could not give back a large statement's arguments"); lines != "" {
		t.Errorf("the abort-marked release logged a warning:\n%s", lines)
	}
	if next == backend {
		t.Errorf("the next acquire reused aborted backend %d", next)
	}
	if after := pool.pool.Stat().NewConnsCount(); after != before+1 {
		t.Errorf("the pool dialed %d connections after the release, want 1", after-before)
	}
}

type statementRun func(ctx context.Context, pool *pgxpool.Pool, statement string, args ...any) error

func runAlone(ctx context.Context, pool *pgxpool.Pool, statement string, args ...any) error {
	_, err := pool.Exec(ctx, statement, args...)
	return err
}

func lastInABatch(statement string, args []any) *pgx.Batch {
	batch := &pgx.Batch{}
	batch.Queue("select $1::int", 1)
	batch.Queue(statement, args...)
	return batch
}

func runInABatch(ctx context.Context, pool *pgxpool.Pool, statement string, args ...any) error {
	return pool.SendBatch(ctx, lastInABatch(statement, args)).Close()
}

func runInOneTrip(ctx context.Context, pool *pgxpool.Pool, statement string, args ...any) error {
	return NewPool(pool).SendBatchInOneTrip(ctx, lastInABatch(statement, args)).Close()
}

func runInOneTripOfATransaction(ctx context.Context, pool *pgxpool.Pool, statement string, args ...any) error {
	wrapped := NewPool(pool)
	tx, err := wrapped.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return wrapped.SendTxBatchInOneTrip(ctx, tx, lastInABatch(statement, args)).Close()
}

func runWithLargeArgument(ctx context.Context, t *testing.T, pool *pgxpool.Pool, row largeArgumentRow) {
	t.Helper()
	err := row.run(ctx, pool, row.statement, "a", row.argument(strings.Repeat("x", 8<<20)), row.last)
	if row.fails != (err != nil) {
		t.Fatalf("run the statement with an 8 MiB argument and %#v after it: %v", row.last, err)
	}
}

func liveHeap() uint64 {
	runtime.GC()
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}
