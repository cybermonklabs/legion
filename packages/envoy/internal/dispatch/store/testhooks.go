package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
)

const LargeArgumentBytesForTest = largeArgumentBytes

// CountedArgumentBytesForTest is how many of arg's bytes argumentReleaser counts toward
// largeArgumentBytes (knownArgumentBytes), 0 for a kind it does not count. A test in package api
// reads every large write's arguments with it, so it holds those writes to the kinds the release
// counts and not to a copy of that list.
func CountedArgumentBytesForTest(arg any) int {
	counted, _ := knownArgumentBytes(arg, 0)
	return counted
}

// SetLockingDeadlineForTest sets the Deadline of s's lock discipline (locking) to d
// (pgmigrate.Locking.Deadline). A test-support package outside this one cannot reach the field, so
// storetest sets it through this call on each store it makes. It changes s alone: every other Store
// keeps its own Deadline, and a Store Open returns keeps the zero value, production's. The field
// has no lock, so the caller sets it before s runs anything that reads it.
func (s *Store) SetLockingDeadlineForTest(d clock.Deadline) { s.locking.Deadline = d }

// RetiredIndexRebuildsForTest is, for each index this release retires (RetiredIndexes), the
// statement that builds it again as its migration built it, concurrently, for a test that runs on a
// database whose index RetireIndexes already dropped (storetest's template) to have one to retire.
// It is not the rollback's statement: a rollback first drops whatever graph of that name stands, a
// stale or a not-valid one, and builds it again without `if not exists` (store/README.md,
// "Retired indexes").
func RetiredIndexRebuildsForTest() []string {
	statements := make([]string, len(retiredIndexes))
	for i, index := range retiredIndexes {
		statements[i] = "create index concurrently if not exists " + pgx.Identifier{index.name}.Sanitize() + " on " + index.qualifiedTable() + " " + index.build
	}
	return statements
}

// SetLockingRetryBudgetForTest changes only s's migration retry budget, keeping production's
// lock_timeout and lock watch. The caller sets it before any concurrent migration runner use,
// as with SetLockingDeadlineForTest.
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
