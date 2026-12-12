package graphcensus

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// markStaleDocuments uses the existing bounded document walk for stale store projections and,
// at rule 2, missing complete facts. A null index version with no mark must also be marked:
// an earlier build can pay that version but cannot pay rule 2's complete-facts debt.
// The batch rechecks under owner and document locks, so either old-payment race order keeps
// the newer-rule mark. Retirement filtering stays on the walk as before.
func markStaleDocuments(ctx context.Context, database *store.Store, rule int) ([]string, error) {
	var marked []string
	after := "00000000-0000-0000-0000-000000000000"
	for {
		rows, err := database.Pool.Query(ctx, StaleDocumentsStatement, after, backfillBatch, rule)
		if err != nil {
			return marked, fmt.Errorf("read the documents another release indexed after the store: %w", err)
		}
		batch, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return marked, fmt.Errorf("read the documents another release indexed after the store: %w", err)
		}
		if len(batch) == 0 {
			return marked, nil
		}
		after = batch[len(batch)-1]
		written, err := markStaleBatch(ctx, database, batch, rule)
		if err != nil {
			return marked, err
		}
		marked = append(marked, written...)
		if len(batch) < backfillBatch {
			return marked, nil
		}
	}
}

// StaleDocumentsStatement is markStaleDocuments' selection: at most $2 documents past $1, in id
// order, that another release indexed after this release's store last stated them, that are not
// retired (refs.DocumentRetired) and that hold no mark of the marking rule $3 or a higher one. A
// mark of a lower rule is read as no mark (refs.OwedMarkAbsent), so markStaleBatch raises it to
// $3.
//
// Rule 2 includes missing-facts rows and existing null-index-version rows with no mark.
var StaleDocumentsStatement = `
	select artifact_id::text from document_block_versions
	where (store_version < version or $3::integer >= 2 and (version is null or facts_version is distinct from version)) and ` + refs.OwedMarkAbsent("", "$3::integer") + `
	  and artifact_id > $1::uuid and not ` + refs.DocumentRetired(`document_block_versions.artifact_id`) + `
	order by artifact_id
	limit $2
`

// markStaleBatch marks the documents of one batch in one transaction, under the locks a version
// write holds while it writes a document's blocks (lockBlockDocuments), and only those whose two
// versions still say so under them (StaleBatchMarkStatement): an index pass of this release that
// reached a document in between has stated its blocks at the version it indexed, and owes it
// nothing. It answers the documents it marked.
func markStaleBatch(ctx context.Context, database *store.Store, batch []string, rule int) ([]string, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin the batch of documents another release indexed: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockBlockDocuments(ctx, tx, batch); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, StaleBatchMarkStatement, batch, rule)
	if err != nil {
		return nil, fmt.Errorf("mark the documents another release indexed after the store: %w", err)
	}
	marked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("mark the documents another release indexed after the store: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit the batch of documents another release indexed: %w", err)
	}
	return marked, nil
}

// StaleBatchMarkStatement is markStaleBatch's mark, at the marking rule $2, of each document of
// $1 whose store still stands below its version and that holds no mark of $2 or a higher rule:
// a mark of a lower rule is read as no mark (refs.OwedMarkAbsent) and raised to $2, keeping its
// time, and a document that holds no mark takes $2 and now. It answers the documents it marked.
var StaleBatchMarkStatement = `
	update document_block_versions set store_owed_at = coalesce(store_owed_at, now()), store_owed_rule = $2::integer
	where artifact_id = any($1::uuid[]) and (store_version < version or $2::integer >= 2 and (version is null or facts_version is distinct from version))
	  and ` + refs.OwedMarkAbsent("", "$2::integer") + `
	returning artifact_id::text
`
