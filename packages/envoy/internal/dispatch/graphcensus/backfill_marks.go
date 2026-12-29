package graphcensus

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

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

var StaleDocumentsStatement = `
	select artifact_id::text from document_block_versions
	where store_version < version and ` + refs.OwedMarkAbsent("", "$3::integer") + `
	  and artifact_id > $1::uuid and not ` + refs.DocumentRetired(`document_block_versions.artifact_id`) + `
	order by artifact_id
	limit $2
`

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

var StaleBatchMarkStatement = `
	update document_block_versions set store_owed_at = coalesce(store_owed_at, now()), store_owed_rule = $2::integer
	where artifact_id = any($1::uuid[]) and store_version < version
	  and ` + refs.OwedMarkAbsent("", "$2::integer") + `
	returning artifact_id::text
`
