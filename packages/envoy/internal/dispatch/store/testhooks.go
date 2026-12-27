package store

import (
	"context"
	"fmt"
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

func (s *Store) SetLockingRetryBudgetForTest(budget time.Duration) { s.locking.RetryBudget = budget }

func (s *Store) StandingOwableIndexesForTest(ctx context.Context) (owable int, standing []pgx.Identifier, err error) {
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
