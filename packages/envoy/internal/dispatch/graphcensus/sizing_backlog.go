package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func blockIndexBacklogQuery(schema backlogSchema, form versions.Form) string {
	return backlogQueryOf(refs.OwedBlockIndexDebtsOver(schema.markRule, schema.retirements, form))
}

type backlogSchema struct{ markRule, retirements bool }

func backlogQueryOf(debts string) string {
	return `
	select count(*), min(owed.owed_at) from (` + debts + `
	) owed`
}

const backlogSchemaQuery = `select exists (
	select 1 from pg_attribute
	where attrelid = to_regclass('document_block_versions') and attname = 'store_owed_rule' and not attisdropped),
	to_regclass('artifact_retirements') is not null`

const backlogClockQuery = `select created_at from events order by id desc limit 1`

type BlockIndexBacklog struct {
	Documents    int64
	OldestOwedAt time.Time
	ClockAt      time.Time
}

// Age is how long the oldest owed document has waited: from the write that owed it the index
// to the newest write the database recorded. Zero where nothing is owed, where the database
// recorded no write, and where the debt is newer than that write, which is the write that owed
// it arriving after the last event the clock read.
func (b BlockIndexBacklog) Age() time.Duration {
	if b.OldestOwedAt.IsZero() || b.ClockAt.IsZero() || !b.ClockAt.After(b.OldestOwedAt) {
		return 0
	}
	return b.ClockAt.Sub(b.OldestOwedAt)
}

func readBlockIndexBacklog(ctx context.Context, tx pgx.Tx, form versions.Form) (BlockIndexBacklog, error) {
	var backlog BlockIndexBacklog
	var oldest *time.Time
	var schema backlogSchema
	if err := tx.QueryRow(ctx, backlogSchemaQuery).Scan(&schema.markRule, &schema.retirements); err != nil {
		return BlockIndexBacklog{}, fmt.Errorf("read whether the backfill's mark and artifact_retirements exist: %w", err)
	}
	var args []any
	if schema.markRule {
		args = []any{refs.BlockIndexMarkingRule}
	}
	if err := tx.QueryRow(ctx, blockIndexBacklogQuery(schema, form), args...).Scan(&backlog.Documents, &oldest); err != nil {
		return BlockIndexBacklog{}, fmt.Errorf("read the documents owed a block index: %w", err)
	}
	if oldest != nil {
		backlog.OldestOwedAt = *oldest
	}
	var clock *time.Time
	if err := tx.QueryRow(ctx, backlogClockQuery).Scan(&clock); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return BlockIndexBacklog{}, fmt.Errorf("read the newest write the database recorded: %w", err)
	}
	if clock != nil {
		backlog.ClockAt = *clock
	}
	return backlog, nil
}

const backlogDatedBy = "the created_at of the latest markdown version each owed document holds," +
	" the write that owed it the index, or the document's own created_at where it holds no version"
