package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const EmbeddingsWriteCountsRollUpAge = 2 * time.Hour

const EmbeddingsWriteCountsRetention = 35 * 24 * time.Hour

const EmbeddingsWriteCountsSweepLimit = 10000

const embeddingsWriteCountsClasses = 5

const embeddingsWriteCountsGroups = embeddingsWriteCountsClasses * (int(EmbeddingsWriteCountsRetention/time.Hour) + 2)

const sweepExpiredWriteCounts = `
	delete from embeddings_write_counts
	where ctid = any(array(
		select ctid from embeddings_write_counts
		where at < date_trunc('hour', now() - make_interval(secs => $1), 'UTC')
		order by at
		limit $2))`

const rollUpWriteCounts = `
	with prefix as (
		select ctid as tid, class, at
		from embeddings_write_counts
		where at < now() - make_interval(secs => $1)
		  and at >= date_trunc('hour', now() - make_interval(secs => $2), 'UTC')
		order by at
		limit $4
	), candidates as (
		select tid, class, date_trunc('hour', at, 'UTC') as hour,
		       count(*) over w as group_rows,
		       row_number() over (w order by at, tid) as nth
		from prefix
		window w as (partition by date_trunc('hour', at, 'UTC'), class)
	), groups as (
		select hour, class, group_rows,
		       sum(group_rows) over (order by hour, class) - group_rows as rows_before
		from candidates
		where nth = 1 and group_rows > 1
	), chosen as (
		select c.tid
		from candidates c join groups g on g.hour = c.hour and g.class = c.class
		where (g.rows_before = 0 and c.nth <= $3) or g.rows_before + g.group_rows <= $3
	), rolled as (
		delete from embeddings_write_counts
		where ctid = any(array(select tid from chosen))
		returning class, n, date_trunc('hour', at, 'UTC') as hour
	), summed as (
		insert into embeddings_write_counts (class, n, at)
		select class, sum(n), hour from rolled group by class, hour
	)
	select count(*) from rolled`

func SweepEmbeddingsWriteCounts(ctx context.Context, pool *Pool, limit int) (rolled, expired int64, err error) {
	if limit < 2 {
		return 0, 0, fmt.Errorf("sweep the write counts: a limit of %d folds no pair of rows; give 2 or more", limit)
	}
	tag, err := pool.Exec(ctx, sweepExpiredWriteCounts, EmbeddingsWriteCountsRetention.Seconds(), limit)
	if err != nil {
		return 0, 0, fmt.Errorf("delete the write counts past %v: %w", EmbeddingsWriteCountsRetention, err)
	}
	expired = tag.RowsAffected()
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, expired, fmt.Errorf("begin the fold of the write counts: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if rolled, err = foldWriteCounts(ctx, tx, limit); err != nil {
		return 0, expired, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, expired, fmt.Errorf("commit the fold of the write counts: %w", err)
	}
	return rolled, expired, nil
}

const foldWriteCountsSettings = `set local enable_seqscan = off; set local enable_bitmapscan = off`

func foldWriteCounts(ctx context.Context, tx pgx.Tx, limit int) (int64, error) {
	if _, err := tx.Exec(ctx, foldWriteCountsSettings); err != nil {
		return 0, fmt.Errorf("set the fold's planner settings: %w", err)
	}
	var rolled int64
	if err := tx.QueryRow(ctx, rollUpWriteCounts, rollUpWriteCountsArgs(limit)...).Scan(&rolled); err != nil {
		return 0, fmt.Errorf("fold the write counts past %v into hours: %w", EmbeddingsWriteCountsRollUpAge, err)
	}
	return rolled, nil
}

func rollUpWriteCountsArgs(limit int) []any {
	return []any{EmbeddingsWriteCountsRollUpAge.Seconds(), EmbeddingsWriteCountsRetention.Seconds(), limit, limit + embeddingsWriteCountsGroups}
}
