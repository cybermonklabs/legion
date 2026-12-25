package store

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

const DocumentSearchFillBatch = 1000

func fillDocumentSearchBatchQuery(form versions.Form) string {
	return `
	with progress as (
		select artifact_id from document_search_backfill for update
	), batch as (
		select distinct v.artifact_id
		  from artifact_versions v
		 where ` + form.IsDocument("v") + `
		   and v.artifact_id > (select artifact_id from progress)
		 order by v.artifact_id
		 limit $1
	), latest as (
		select distinct on (v.artifact_id) v.artifact_id, v.number, v.created_at, ` + form.SearchOf("v") + ` as search
		  from artifact_versions v
		 where ` + form.IsDocument("v") + `
		   and v.artifact_id in (select artifact_id from batch)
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
		           (select b.artifact_id from batch b order by b.artifact_id desc limit 1),
		           document_search_backfill.artifact_id),
		       done = not exists (select 1 from batch)
		returning done
	)
	select (select count(*) from filled), (select done from moved)
`
}

func DocumentSearchFillDone(ctx context.Context, q Queryer) (bool, error) {
	var done bool
	if err := q.QueryRow(ctx, "select coalesce(done, false) from document_search_backfill").Scan(&done); err != nil {
		return false, fmt.Errorf("read the document_search fill's progress: %w", err)
	}
	return done, nil
}
func (s *Store) FillDocumentSearch(ctx context.Context, form versions.Form) (int64, error) {
	done, err := DocumentSearchFillDone(ctx, s.Pool)
	if err != nil {
		return 0, err
	}
	if done {
		return 0, nil
	}
	query := fillDocumentSearchBatchQuery(form)
	var written, batches int64
	for {
		rows, finished, err := s.fillDocumentSearchBatch(ctx, query)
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

func (s *Store) fillDocumentSearchBatch(ctx context.Context, query string) (int64, bool, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin a document_search fill batch: %w", err)
	}
	defer tx.Rollback(ctx)
	var written int64
	var finished bool
	if err := tx.QueryRow(ctx, query, DocumentSearchFillBatch).Scan(&written, &finished); err != nil {
		return 0, false, fmt.Errorf("fill a batch of document_search: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit a document_search fill batch: %w", err)
	}
	return written, finished, nil
}
