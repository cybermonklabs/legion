package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
)

const LargeArgumentBytesForTest = largeArgumentBytes

func CountedArgumentBytesForTest(arg any) int {
	counted, _ := knownArgumentBytes(arg, 0)
	return counted
}

func (s *Store) SetLockingDeadlineForTest(d clock.Deadline) { s.locking.Deadline = d }

func RetiredIndexRebuildsForTest() []string {
	statements := make([]string, len(retiredIndexes))
	for i, index := range retiredIndexes {
		statements[i] = "create index concurrently if not exists " + pgx.Identifier{index.name}.Sanitize() + " on " + index.qualifiedTable() + " " + index.build
	}
	return statements
}

func (s *Store) SetLockingRetryBudgetForTest(budget time.Duration) { s.locking.RetryBudget = budget }

// HistoryFillWriteForTest is the write statement of entity's history fill, which each range of
// FillHistory runs over the events whose id is between its $1 and $2. A test in another package
// runs it over the events it names inside a transaction it rolls back, which FillHistory, each
// range a transaction of its own, cannot join.
func HistoryFillWriteForTest(entity string) string { return historyFillWrites[entity] }

// RangesForTest is opts with FillHistory ended after ranges ranges have written, the fill still owed
// where they did not reach its end: a test's fill stopped part way. No server sets it.
func (opts HistoryFillOptions) RangesForTest(ranges int) HistoryFillOptions {
	opts.ranges = ranges
	return opts
}

// RunHistoryGateOnClockForTest is RunHistoryGate whose wait between two reads runs on c, so a
// test moves it one re-read at a time (clocktest.Fake). No server calls it.
func RunHistoryGateOnClockForTest(ctx context.Context, s *Store, gate *HistoryGate, c clock.Clock) {
	runHistoryGate(ctx, s, gate, c)
}
