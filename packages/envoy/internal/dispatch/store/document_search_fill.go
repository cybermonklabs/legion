package store

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

// Fifty room locks leave room for the batch's bookkeeping in the shared lock table.
const DocumentSearchFillBatch = 50

const documentSearchFillIDs = `
	with progress as materialized (
		select artifact_id from document_search_backfill for update
	)
	select array(
		select distinct v.artifact_id
		from artifact_versions v
		where v.markdown is not null and v.artifact_id > progress.artifact_id
		order by v.artifact_id limit $1
	)::text[] from progress
`

const documentSearchFillRoomLocks = `
	select pg_advisory_xact_lock(hashtext(id::text))
	from unnest($1::uuid[]) as document(id)
	order by id
`

const fillDocumentSearchBatchQuery = `
	with latest as (
		select distinct on (v.artifact_id) v.artifact_id, v.number, v.created_at, v.search
		from artifact_versions v
		where v.markdown is not null and v.artifact_id = any($1::uuid[])
		order by v.artifact_id, v.number desc
	), filled as (
		insert into document_search (artifact_id, number, created_at, search)
		select artifact_id, number, created_at, search from latest
		on conflict (artifact_id) do update
		set number = excluded.number, created_at = excluded.created_at, search = excluded.search
		where excluded.number >= document_search.number
		returning 1
	), moved as (
		update document_search_backfill
		set artifact_id = coalesce(
			(select id from unnest($1::uuid[]) as document(id) order by id desc limit 1),
			document_search_backfill.artifact_id),
		    done = coalesce(cardinality($1::uuid[]), 0) = 0
		returning done
	)
	select (select count(*) from filled), (select done from moved)
`

func (s *Store) FillDocumentSearch(ctx context.Context) (int64, error) {
	var done bool
	if err := s.Pool.QueryRow(ctx, "select done from document_search_backfill").Scan(&done); err != nil {
		return 0, fmt.Errorf("read the document_search fill's progress: %w", err)
	}
	if done {
		return 0, nil
	}
	var written, batches int64
	for {
		rows, finished, err := s.fillDocumentSearchBatch(ctx)
		if err != nil {
			return written, err
		}
		written += rows
		batches++
		slog.Info("dispatch: document_search fill committed a batch", "rows", rows, "written", written, "batches", batches)
		if finished {
			slog.Info("dispatch: document_search fill finished", "rows", written, "batches", batches)
			return written, nil
		}
	}
}

func (s *Store) fillDocumentSearchBatch(ctx context.Context) (int64, bool, error) {
	ctx = WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin a document_search fill batch: %w", err)
	}
	defer tx.Rollback(ctx)
	var ids []string
	if err := tx.QueryRow(ctx, documentSearchFillIDs, DocumentSearchFillBatch).Scan(&ids); err != nil {
		return 0, false, fmt.Errorf("read a batch of document_search: %w", err)
	}
	if err := lockDocumentSearchRooms(ctx, tx, ids); err != nil {
		return 0, false, fmt.Errorf("lock the rooms of a document_search batch: %w", err)
	}
	var written int64
	var finished bool
	if err := tx.QueryRow(ctx, fillDocumentSearchBatchQuery, ids).Scan(&written, &finished); err != nil {
		return 0, false, fmt.Errorf("fill a batch of document_search: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit a document_search fill batch: %w", err)
	}
	return written, finished, nil
}

func lockDocumentSearchRooms(ctx context.Context, tx pgx.Tx, ids []string) error {
	_, err := tx.Exec(ctx, documentSearchFillRoomLocks, ids)
	return err
}
