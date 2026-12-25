package store

import (
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const LargeArgumentBytesForTest = largeArgumentBytes

func CountedArgumentBytesForTest(arg any) int {
	counted, _ := knownArgumentBytes(arg, 0)
	return counted
}

func (s *Store) SetLockingDeadlineForTest(d clock.Deadline) { s.locking.Deadline = d }

// SetLockingTimeoutForTest changes only this store and must be called before concurrent use.
func (s *Store) SetLockingTimeoutForTest(timeout time.Duration) { s.locking.Timeout = timeout }

func RetiredIndexRebuildsForTest() []string {
	statements := make([]string, len(retiredIndexes))
	for i, index := range retiredIndexes {
		statements[i] = "create index concurrently if not exists " + pgx.Identifier{index.name}.Sanitize() + " on " + index.qualifiedTable() + " " + index.build
	}
	return statements
}

// MigrationLockKeyForTest is the advisory key the runner's applying session holds, by which a test
// tells that session from the runner's lock watch and diagnosis connections.
const MigrationLockKeyForTest = migrationLockKey

func (s *Store) SetLockingRetryBudgetForTest(budget time.Duration) { s.locking.RetryBudget = budget }
