package store

import (
	"context"
	"fmt"
)

// CycleCleanupUndecided reports whether indexupkeep's record holds a cycle cleanup vacuum of table,
// named '<schema>.<table>' as the catalog spells it, that has started and whose end is not yet
// decided: its row of index_upkeep_tables keeps the cleanup's start until a pass decides that end.
// The freeze reads it before each VACUUM below the near-limit bound and leaves such a table to the
// cleanup, so a vacuum the table takes meanwhile is the cleanup's own.
func CycleCleanupUndecided(ctx context.Context, q Queryer, table string) (bool, error) {
	var undecided bool
	if err := q.QueryRow(ctx, `select exists (select from public.index_upkeep_tables
		where table_name = $1 and cleanup_started_at is not null)`, table).Scan(&undecided); err != nil {
		return false, fmt.Errorf("read whether %s has an undecided cycle cleanup: %w", table, err)
	}
	return undecided, nil
}
