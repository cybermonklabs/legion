package graphcensus

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type fillRuns bool

const (
	fillRunsOnce   fillRuns = true
	fillIsRepeated fillRuns = false
)

func writeUnderOwners[Row any](ctx context.Context, database *store.Store, what string, runs fillRuns, batch []Row,
	lock, write func(ctx context.Context, tx pgx.Tx, part []Row) error,
) error {
	for len(batch) > 0 {
		var part []Row
		if err := database.Pool.InBackground(ctx, store.BackgroundStep{
			Name: "graph-backfill", Subject: what, Hold: -1, OutsidePlaces: bool(runs),
			Opening: func(ctx context.Context, tx pgx.Tx, most int) error {
				part = batch
				if most > 0 {
					part = batch[:min(most, len(batch))]
				}
				return lock(ctx, tx, part)
			},
			Work: func(ctx context.Context, tx pgx.Tx) error { return write(ctx, tx, part) },
		}); err != nil {
			return fmt.Errorf("backfill a batch of %s: %w", what, err)
		}
		batch = batch[len(part):]
	}
	return nil
}

func lockBlockDocuments(ctx context.Context, tx pgx.Tx, documents []string) error {
	if err := lockDocumentOwners(ctx, tx, `id = any($1::uuid[])`, documents); err != nil {
		return err
	}
	return lockBlockIndexRows(ctx, tx, documents)
}

func lockBlockIndexRows(ctx context.Context, tx pgx.Tx, documents []string) error {
	for _, document := range slices.Compact(slices.Sorted(slices.Values(documents))) {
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

func lockBlockIndexRow(ctx context.Context, tx pgx.Tx, document string) error {
	if err := store.ExecLockWait(ctx, tx, refs.RevisionFenceLock, document); err != nil {
		return fmt.Errorf("lock the block index row of document %s: %w", document, err)
	}
	return nil
}
