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

// SetLockingForTest runs each later migration, search index build and index retirement of s on c.
// Each lock wait, an index build's included, and the retry budget take lockTimeout, and each
// statement takes statementTimeout. It leaves the Deadline to SetLockingDeadlineForTest.
func (s *Store) SetLockingForTest(c clock.Clock, lockTimeout, statementTimeout time.Duration) {
	s.locking.Clock = c
	s.locking.Timeout = lockTimeout
	s.locking.IndexBuildTimeout = lockTimeout
	s.locking.RetryBudget = lockTimeout
	s.locking.StatementTimeout = statementTimeout
}

func RetiredIndexRebuildsForTest() []string {
	statements := make([]string, len(retiredIndexes))
	for i, index := range retiredIndexes {
		statements[i] = "create index concurrently if not exists " + pgx.Identifier{index.name}.Sanitize() + " on " + index.qualifiedTable() + " " + index.build
	}
	return statements
}

func (s *Store) SetLockingRetryBudgetForTest(budget time.Duration) { s.locking.RetryBudget = budget }
