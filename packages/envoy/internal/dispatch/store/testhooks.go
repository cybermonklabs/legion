package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const LargeArgumentBytesForTest = largeArgumentBytes

const MigrationLockKeyForTest = migrationLockKey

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

func (s *Store) SetMigrationStatementObserverForTest(observe func(context.Context, pgx.Tx, pgmigrate.Migration) error) {
	s.locking.AfterStatementsForTest = observe
}

func (s *Store) SetMigrationRecordObserverForTest(observe func(context.Context, pgx.Tx, pgmigrate.Migration) error) {
	s.afterMigrationRecord = observe
}

func (s *Store) SetAfterNonTransactionalStatementForTest(observe func(context.Context, *pgx.Conn) error) {
	s.afterNonTransactionalStatement = observe
}
