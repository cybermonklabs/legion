package store

import (
	"strings"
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

func RetiredIndexRebuildsForTest() []string {
	statements := make([]string, len(retiredIndexes))
	for i, index := range retiredIndexes {
		statements[i] = "create index concurrently if not exists " + pgx.Identifier{index.name}.Sanitize() + " on " + index.qualifiedTable() + " " + index.build
	}
	return statements
}

// StagingLookupForTest is the lookup of a batch by its first members, as the file of merge_bot_member_keys gives it.
func StagingLookupForTest() (string, error) {
	file, err := migrationFiles.ReadFile("migrations/20261225193811_merge_bot_member_keys.up.sql")
	if err != nil {
		return "", err
	}
	var statement strings.Builder
	for line := range strings.Lines(string(file)) {
		if text, given := strings.CutPrefix(line, "--   "); given {
			statement.WriteString(text)
		}
	}
	return statement.String(), nil
}

func (s *Store) SetLockingRetryBudgetForTest(budget time.Duration) { s.locking.RetryBudget = budget }
