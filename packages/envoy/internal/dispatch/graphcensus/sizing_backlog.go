package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// blockIndexBacklogQueries is what the block-index reconciliation still owes documents, one text
// for each state of the schema the sizing can find (backlogSchema): how many documents are owed an
// index, and when the oldest of those debts was incurred. It is the read for somebody holding the
// database and not the server's log, and the sizing can take it on a database whose migrations the
// running build has not applied yet. The mark's rule (store_owed_rule, migration 20261120122600)
// and artifact_retirements (migration 20261117002045) come from separate migrations, so such a
// database can hold either without the other, and a text that names a table or a column the
// database lacks fails as Postgres parses it. So readBlockIndexBacklog reads both from the schema
// (backlogSchemaQuery) and takes the text of the state it finds, which names only what that state
// holds (refs.OwedBlockIndexDebtsOver):
//
//   - with the mark's rule and artifact_retirements, as on a migrated database, the documents that
//     hold no indexed version (document_block_versions.version null) or hold this build's own mark
//     (store_owed_at, which the backfill and every debt this build owes beside the null version
//     set) of a kind a build of this binary's marking rule lists (refs.OwedMarkListed), and no
//     retired document, whatever its row holds, since the block index leaves it out
//     (refs.DocumentNotRetired). The server's own tick reads and logs the same two figures from
//     this text (refs.OwedBlockIndexDebts, docs.ReconcileBlockIndex).
//   - with the mark's rule and no artifact_retirements, every document that holds no indexed
//     version or holds such a mark: the database holds no retired document.
//   - with artifact_retirements and no mark's rule, the documents that hold no indexed version,
//     and no retired document: the text reads no mark.
//   - with neither, every document that holds no indexed version.
//
// A text that reads the mark binds the marking rule as $1, and the others bind nothing.
//
// Nothing dates a debt, so the rows are dated by the write that owed them, which is what
// refs.OwedBlockIndexDebtsOver derives; the tick's own read of the same backlog derives it from
// that one function too, so the two figures cannot drift.
var blockIndexBacklogQueries = map[backlogSchema]string{
	{markRule: true, retirements: true}:   backlogQueryOf(refs.OwedBlockIndexDebtsOver(true, true)),
	{markRule: true, retirements: false}:  backlogQueryOf(refs.OwedBlockIndexDebtsOver(true, false)),
	{markRule: false, retirements: true}:  backlogQueryOf(refs.OwedBlockIndexDebtsOver(false, true)),
	{markRule: false, retirements: false}: backlogQueryOf(refs.OwedBlockIndexDebtsOver(false, false)),
}

// backlogSchema is what a database holds of the two objects that pick the backlog's text
// (backlogSchemaQuery): the mark's rule, and artifact_retirements.
type backlogSchema struct{ markRule, retirements bool }

// backlogQueryOf is the backlog's two figures over debts, one of refs' owed-debt texts: how many
// documents it lists, and the oldest of their debts.
func backlogQueryOf(debts string) string {
	return `
	select count(*), min(owed.owed_at) from (` + debts + `
	) owed`
}

// backlogSchemaQuery is whether the database holds the mark's rule (store_owed_rule) and whether
// it holds artifact_retirements (backlogSchema), which pick the backlog's text
// (readBlockIndexBacklog).
const backlogSchemaQuery = `select exists (
	select 1 from pg_attribute
	where attrelid = to_regclass('document_block_versions') and attname = 'store_owed_rule' and not attisdropped),
	to_regclass('artifact_retirements') is not null`

// backlogClockQuery is the newest write the database recorded: the created_at of its highest
// event id, read through events_pkey. It is the clock the oldest debt's age is measured
// against, in place of now(), because this report must print the same bytes twice over an
// unchanged database and an age against now() would move between the two runs. The same clock
// dates every write rate above it, and a document version write appends an event of its own,
// so the gap between the two is the reconciliation's own lag behind the writes it serves. A
// database that recorded no event at all has no clock, and the age prints as zero against
// `none`.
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

// readBlockIndexBacklog reads what the block-index reconciliation owes documents, through the text
// of the schema state the database holds (blockIndexBacklogQueries), and the clock its age is
// measured against. It refuses nothing: a backlog is a fact for the reader of the report and for
// the driver that watches it grow, and what counts as too large depends on the rate the database
// is written at, which the lines above this one carry.
func readBlockIndexBacklog(ctx context.Context, tx pgx.Tx) (BlockIndexBacklog, error) {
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
	if err := tx.QueryRow(ctx, blockIndexBacklogQueries[schema], args...).Scan(&backlog.Documents, &oldest); err != nil {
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

// backlogDatedBy says on the line itself what dates a document's debt, because no column of
// the schema does and a reader of this report would otherwise have to read the source to know
// what the age is measured from (blockIndexBacklogQueries).
const backlogDatedBy = "the created_at of the latest markdown version each owed document holds," +
	" the write that owed it the index, or the document's own created_at where it holds no version"
