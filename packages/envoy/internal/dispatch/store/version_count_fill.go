package store

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const VersionCountFillBatch = 1000

func FillVersionCounts(ctx context.Context, pool *Pool) (int64, error) {
	var filled, batches int64
	var after *string
	for {
		rows, last, err := fillVersionCountsBatch(ctx, pool, after)
		if isRemovedArtifact(err) {
			slog.Info("dispatch: artifact_version_counts fill batch met an artifact a removal deleted, reading the batch again", "batches", batches)
			continue
		}
		if isDeadlock(err) {
			slog.Info("dispatch: artifact_version_counts fill batch was ended by a deadlock with a version write of two documents, running the batch again", "batches", batches)
			continue
		}
		if err != nil {
			return filled, err
		}
		if last == "" {
			if filled > 0 {
				slog.Info("dispatch: artifact_version_counts fill finished", "rows", filled, "batches", batches)
			}
			return filled, nil
		}
		filled += rows
		batches++
		after = &last
		slog.Info("dispatch: artifact_version_counts fill committed a batch", "rows", rows, "filled", filled, "batches", batches)
	}
}

func fillVersionCountsBatch(ctx context.Context, pool *Pool, after *string) (int64, string, error) {
	var (
		listed pgx.Rows
		err    error
	)
	if after == nil {
		listed, err = pool.Query(ctx, `
			select a.id::text
			  from artifacts a
			 where not exists (select from artifact_version_counts kept where kept.artifact_id = a.id)
			 order by a.id
			 limit $1
		`, VersionCountFillBatch)
	} else {
		listed, err = pool.Query(ctx, `
			select a.id::text
			  from artifacts a
			 where a.id > $1::uuid
			   and not exists (select from artifact_version_counts kept where kept.artifact_id = a.id)
			 order by a.id
			 limit $2
		`, *after, VersionCountFillBatch)
	}
	if err != nil {
		return 0, "", fmt.Errorf("read a batch of artifacts with no stored version count: %w", err)
	}
	ids, err := pgx.CollectRows(listed, pgx.RowTo[string])
	if err != nil {
		return 0, "", fmt.Errorf("read the ids of artifacts with no stored version count: %w", err)
	}
	if len(ids) == 0 {
		return 0, "", nil
	}
	tag, err := pool.Exec(ctx, versionCountFillStatement, ids)
	if err != nil {
		return 0, "", fmt.Errorf("fill a batch of artifact_version_counts: %w", err)
	}
	return tag.RowsAffected(), ids[len(ids)-1], nil
}

const versionCountFillStatement = `
		insert into artifact_version_counts (artifact_id, version_count)
		select a.id, (
		         select count(*)
		           from artifact_versions v
		          where v.artifact_id = a.id
		       )
		  from artifacts a
		 where a.id = any($1::uuid[])
		 order by a.id
		on conflict (artifact_id) do nothing
	`

func isRemovedArtifact(err error) bool {
	return ReadSQLState(err).Is(pgerrcode.ForeignKeyViolation) || RefusedByKeyCheck(err, "artifact_version_counts")
}

func isDeadlock(err error) bool {
	return ReadSQLState(err).Is(pgerrcode.DeadlockDetected)
}
