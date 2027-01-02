package graphcensus

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	var marked []string
	err := writeUnderOwners(ctx, database, "documents another release indexed", fillRunsOnce, batch,
		func(ctx context.Context, tx pgx.Tx, batch []string) error {
			return lockDocumentOwners(ctx, tx, `id = any($1::uuid[])`, batch)
		},
		func(ctx context.Context, tx pgx.Tx, batch []string) error {
			if err := lockBlockIndexRows(ctx, tx, batch); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, StaleBatchMarkStatement, batch, rule)
			if err != nil {
				return fmt.Errorf("mark the documents another release indexed after the store: %w", err)
			}
			written, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return fmt.Errorf("mark the documents another release indexed after the store: %w", err)
			}
			marked = append(marked, written...)
			return nil
		})
	return marked, err
}

var StaleBatchMarkStatement = `
	update document_block_versions set store_owed_at = coalesce(store_owed_at, now()), store_owed_rule = $2::integer
	where artifact_id = any($1::uuid[]) and store_version < version
	  and ` + refs.OwedMarkAbsent("", "$2::integer") + `
	returning artifact_id::text
`
