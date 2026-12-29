package store

import (
	"context"
	"runtime"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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
