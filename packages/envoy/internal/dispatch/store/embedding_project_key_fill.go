package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/poolguard"
)

var ErrEmbeddingProjectKeyProgressGone = errors.New("the embeddings project_key fill has no progress row to read")

const EmbeddingProjectKeyBatch = 200

var embeddingProjectKeyProgressEvery = 30 * time.Second

const fillEmbeddingProjectKeysCursorQuery = `select kind, id from embeddings_project_key_backfill for update`

// The fill locks the rows it labels in the order in which a change of their owner's keys takes them
// (RowSecurityClasses), or the two can deadlock.
const fillEmbeddingProjectKeysBatchQuery = `
	with batch as materialized (
		select e.kind, e.id,
		       case when e.project_key is null then embeddings_owner_project_key(e.kind, e.id) end as owner_project_key
		  from embeddings e
		 where (e.kind, e.id) > ($1::text, $2::text)
		 order by e.kind, e.id
		 limit $3
	), last as (
		select b.kind, b.id from batch b order by b.kind desc, b.id desc limit 1
	), locked as materialized (
		select e.kind, e.id, b.owner_project_key
		  from batch b join embeddings e on e.kind = b.kind and e.id = b.id
		 where e.project_key is null and b.owner_project_key is not null
		 order by e.kind, e.id
		   for no key update of e
	), labelled as (
		update embeddings e
		   set project_key = l.owner_project_key
		  from locked l
		 where e.kind = l.kind and e.id = l.id
		returning e.project_key
	), moved as (
		update embeddings_project_key_backfill
		   set kind = coalesce((select kind from last), embeddings_project_key_backfill.kind),
		       id = coalesce((select id from last), embeddings_project_key_backfill.id),
		       done = not exists (select 1 from last)
		returning done
	)
	select (select count(project_key) from labelled), (select done from moved)`

func (s *Store) EmbeddingProjectKeyFillDone(ctx context.Context) (bool, error) {
	var done bool
	if err := s.Pool.QueryRow(ctx, "select done from embeddings_project_key_backfill").Scan(&done); err != nil {
		return false, fmt.Errorf("read whether the embeddings project_key fill is finished: %w",
			progressRowGone(ErrEmbeddingProjectKeyProgressGone, err))
	}
	return done, nil
}

func (s *Store) FillEmbeddingProjectKeys(ctx context.Context) (int64, error) {
	var fromKind, fromID string
	var done bool
	if err := s.Pool.QueryRow(ctx, "select kind, id, done from embeddings_project_key_backfill").
		Scan(&fromKind, &fromID, &done); err != nil {
		return 0, fmt.Errorf("read the embeddings project_key fill's progress: %w",
			progressRowGone(ErrEmbeddingProjectKeyProgressGone, err))
	}
	if done {
		slog.Info("dispatch: the embeddings project_key fill has nothing to do: every row stored before this release carries its project")
		return 0, nil
	}
	started := time.Now()
	slog.Info("dispatch: the embeddings project_key fill began",
		"from_kind", fromKind, "from_id", fromID, "batch", EmbeddingProjectKeyBatch)
	var labelled, batches int64
	said := started
	for {
		rows, finished, err := s.fillEmbeddingProjectKeysBatch(ctx)
		if err != nil {
			return labelled, err
		}
		labelled += rows
		batches++
		if finished {
			slog.Info("dispatch: the embeddings project_key fill finished",
				"rows", labelled, "batches", batches, "duration", time.Since(started))
			return labelled, nil
		}
		if now := time.Now(); now.Sub(said) >= embeddingProjectKeyProgressEvery {
			said = now
			slog.Info("dispatch: the embeddings project_key fill is labelling",
				"rows", labelled, "batches", batches, "elapsed", now.Sub(started))
		}
	}
}

func (s *Store) fillEmbeddingProjectKeysBatch(ctx context.Context) (int64, bool, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("begin an embeddings project_key fill batch: %w", err)
	}
	defer tx.Rollback(ctx)
	var fromKind, fromID string
	if err := tx.QueryRow(ctx, fillEmbeddingProjectKeysCursorQuery).Scan(&fromKind, &fromID); err != nil {
		return 0, false, fmt.Errorf("take the embeddings project_key fill's cursor: %w",
			progressRowGone(ErrEmbeddingProjectKeyProgressGone, err))
	}
	var labelled int64
	var finished bool
	if err := tx.QueryRow(ctx, fillEmbeddingProjectKeysBatchQuery, fromKind, fromID, EmbeddingProjectKeyBatch).
		Scan(&labelled, &finished); err != nil {
		return 0, false, fmt.Errorf("label a batch of embeddings rows with their project: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, fmt.Errorf("commit an embeddings project_key fill batch: %w", err)
	}
	return labelled, finished, nil
}
