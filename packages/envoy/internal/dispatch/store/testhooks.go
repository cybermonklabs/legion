//go:build testhooks

package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const LargeArgumentBytesForTest = largeArgumentBytes

const MeaningVectorsIndexLockKeyForTest = meaningVectorsIndexLockKey

// TestHooksListener returns the test-hook fan-out's own connection, as Dedicated does. It is no row
// of the pool table, so ListenerConnections counts what production holds.
func (p *Pool) TestHooksListener(ctx context.Context) (*pgx.Conn, error) {
	return p.Dedicated(ctx, p.applicationName("dispatch-test-hooks"))
}

func CountedArgumentBytesForTest(arg any) int {
	counted, _ := knownArgumentBytes(arg, 0)
	return counted
}

func (s *Store) SetLockingDeadlineForTest(d clock.Deadline) { s.locking.Deadline = d }

func (s *Store) SetClockForTest(c clock.Clock) { s.locking.Clock = c }

func RetiredIndexRebuildsForTest() []string {
	statements := make([]string, len(retiredIndexes))
	for i, index := range retiredIndexes {
		statements[i] = "create index concurrently if not exists " + pgx.Identifier{index.name}.Sanitize() + " on " + index.qualifiedTable() + " " + index.build
	}
	return statements
}

func (s *Store) SetLockingRetryBudgetForTest(budget time.Duration) { s.locking.RetryBudget = budget }

// WithoutOwableIndexesEnv, set to 1 in a test process, has each template storetest builds drop
// every index of the store's owable set (Store.OwableIndexes) once it is built, under a name of its
// own, and has each database storetest hands out read once opened, failing its test where one of
// those indexes stands (CheckNoOwableIndexStandsForTest). Such a database is a deployment's while
// the background job still owes those indexes, on which the reads of their tables, and the
// migrations after them, must work as they do with the indexes built.
const WithoutOwableIndexesEnv = "DISPATCH_TEST_WITHOUT_OWABLE_INDEXES"

func (s *Store) standingOwableIndexes(ctx context.Context) (owable int, standing []pgx.Identifier, err error) {
	indexes, err := s.OwableIndexes()
	if err != nil {
		return 0, nil, fmt.Errorf("read the owable indexes: %w", err)
	}
	schemas, names := make([]string, len(indexes)), make([]string, len(indexes))
	for i, index := range indexes {
		schemas[i], names[i] = index.Schema, index.Index
	}
	rows, err := s.Pool.Query(ctx, `select n.nspname::text, c.relname::text
		from unnest($1::text[], $2::text[]) owable (schema, name)
		join pg_namespace n on n.nspname = owable.schema
		join pg_class c on c.relnamespace = n.oid and c.relname = owable.name and c.relkind in ('i', 'I')
		order by 1, 2`, schemas, names)
	if err == nil {
		standing, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (pgx.Identifier, error) {
			var schema, name string
			err := row.Scan(&schema, &name)
			return pgx.Identifier{schema, name}, err
		})
	}
	if err != nil {
		return 0, nil, fmt.Errorf("read which owable indexes stand: %w", err)
	}
	return len(indexes), standing, nil
}

// DropOwableIndexesForTest drops each index of the store's owable set that stands on its database
// (standingOwableIndexes) and no other index, and answers how many it dropped of how many the set
// holds.
func (s *Store) DropOwableIndexesForTest(ctx context.Context) (dropped, owable int, err error) {
	owable, standing, err := s.standingOwableIndexes(ctx)
	if err != nil {
		return 0, 0, err
	}
	if len(standing) > 0 {
		names := make([]string, len(standing))
		for i, index := range standing {
			names[i] = index.Sanitize()
		}
		if _, err := s.Pool.Exec(ctx, "drop index if exists "+strings.Join(names, ", ")); err != nil {
			return 0, owable, fmt.Errorf("drop the owable indexes: %w", err)
		}
	}
	return len(standing), owable, nil
}

// CheckNoOwableIndexStandsForTest answers an error naming, as schema.name, each index of the store's
// owable set that stands on its database (standingOwableIndexes), and nil where none does: the check
// of a test process under WithoutOwableIndexesEnv=1, which drops each such index from every template
// it builds (DropOwableIndexesForTest).
func (s *Store) CheckNoOwableIndexStandsForTest(ctx context.Context) error {
	_, standing, err := s.standingOwableIndexes(ctx)
	if err != nil || len(standing) == 0 {
		return err
	}
	names := make([]string, len(standing))
	for i, index := range standing {
		names[i] = strings.Join(index, ".")
	}
	return fmt.Errorf("the owable indexes %s stand on the database, though %s=1 drops each from every template", strings.Join(names, ", "), WithoutOwableIndexesEnv)
}
