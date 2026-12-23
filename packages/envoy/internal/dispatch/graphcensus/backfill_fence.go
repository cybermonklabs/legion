package graphcensus

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func lockBlockDocuments(ctx context.Context, tx pgx.Tx, documents []string) error {
	slices.Sort(documents)
	documents = slices.Compact(documents)
	if err := lockDocumentOwners(ctx, tx, `id = any($1::uuid[])`, documents); err != nil {
		return err
	}
	for _, document := range documents {
		if err := lockBlockIndexRow(ctx, tx, document); err != nil {
			return err
		}
	}
	return nil
}

func lockDocumentOwners(ctx context.Context, tx pgx.Tx, where string, documents []string) error {
	rows, err := tx.Query(ctx, `
		select id::text, coalesce(issue_key, '') from artifacts where `+where, documents)
	if err != nil {
		return fmt.Errorf("load the owners of a batch's documents: %w", err)
	}
	owned, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var document [2]string
		err := row.Scan(&document[0], &document[1])
		return document, err
	})
	if err != nil {
		return fmt.Errorf("load the owners of a batch's documents: %w", err)
	}
	owners := events.OwnerRows{}
	for _, document := range owned {
		owners.Add(document[1], document[0])
	}
	return events.LockOwnerRows(ctx, tx, owners)
}

// lockBlockIndexRow takes document's document_block_versions row `for no key update` in tx, a
// wait that lifts the session's default statement_timeout and keeps any bound the transaction
// set of its own (store.ExecLockWait): a block-index pass or a settlement of the document ahead
// holds the row through its whole transaction. A document with no row locks nothing.
func lockBlockIndexRow(ctx context.Context, tx pgx.Tx, document string) error {
	if err := store.ExecLockWait(ctx, tx, `
		select 1 from document_block_versions where artifact_id = $1 for no key update
	`, document); err != nil {
		return fmt.Errorf("lock the block index row of document %s: %w", document, err)
	}
	return nil
}
