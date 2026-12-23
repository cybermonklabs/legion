//go:build testhooks

package store

import (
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
