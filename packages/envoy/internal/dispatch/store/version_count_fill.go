package store

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// VersionCountFillBatch is how many unfilled artifacts one transaction of FillVersionCounts locks
// and fills.
const VersionCountFillBatch = 1000

const versionCountFillRetryDelay = 10 * time.Millisecond

// FillVersionCounts fills artifacts.version_count (migration 20261203071000) for artifacts stored
// before the column and its triggers went live, returning how many rows it filled. Boot runs it
// after Migrate and before the server listens (cmd/dispatch/main.go).
//
// Each batch runs in its own READ COMMITTED transaction: first it locks up to VersionCountFillBatch
// rows whose version_count is null (`for no key update skip locked`), then in a second statement it
// counts each locked artifact's rows in artifact_versions and writes version_count. A version
// insert whose trigger acquired the artifact's row lock first commits before the fill locks that
// artifact (so the fill's second statement sees and counts it); one whose trigger arrives after the
// fill locks the artifact waits for the fill's commit and then adds itself to the filled count.
//
// The batches walk the artifacts in id order, each starting after the last id the batch before it
// locked, so the fill reads each unfilled row once rather than scanning the filled ones again at
// every batch. A row a batch skipped because another transaction held its lock stays null; once
// the walk reaches the end, the fill starts it again from the first id until no artifact has a
// null version_count.
func FillVersionCounts(ctx context.Context, pool *Pool) (int64, error) {
	var hasNull bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from artifacts where version_count is null)`).Scan(&hasNull); err != nil {
		return 0, fmt.Errorf("check unfilled artifacts.version_count: %w", err)
	}
	if !hasNull {
		return 0, nil
	}

	var filled, batches int64
	var after *string
	for {
		rows, last, err := fillVersionCountsBatch(ctx, pool, after)
		if err != nil {
			return filled, err
		}
		if rows > 0 {
			filled += rows
			batches++
			after = &last
			slog.Info("dispatch: artifacts.version_count fill committed a batch", "rows", rows, "filled", filled, "batches", batches)
			continue
		}
		var remaining bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from artifacts where version_count is null)`).Scan(&remaining); err != nil {
			return filled, fmt.Errorf("check remaining unfilled artifacts: %w", err)
		}
		if !remaining {
			if filled > 0 {
				slog.Info("dispatch: artifacts.version_count fill finished", "rows", filled, "batches", batches)
			}
			return filled, nil
		}
		// The walk reached the end with rows left null: a batch skipped them for a lock another
		// transaction held. Walk again from the first id once that transaction has had a moment.
		after = nil
		timer := time.NewTimer(versionCountFillRetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return filled, ctx.Err()
		case <-timer.C:
		}
	}
}

// fillVersionCountsBatch locks and fills up to VersionCountFillBatch null artifacts whose id comes
// after after (every id where after is nil) in one transaction, returning the number of rows
// written and the last id it locked.
func fillVersionCountsBatch(ctx context.Context, pool *Pool, after *string) (int64, string, error) {
	ctx = WithTransactionTracking(ctx)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, "", fmt.Errorf("begin an artifacts.version_count fill batch: %w", err)
	}
	defer tx.Rollback(ctx)

	locked, err := tx.Query(ctx, `
		select id::text
		  from artifacts
		 where version_count is null
		   and ($2::uuid is null or id > $2::uuid)
		 order by id
		 limit $1
		   for no key update skip locked
	`, VersionCountFillBatch, after)
	if err != nil {
		return 0, "", fmt.Errorf("lock a batch of unfilled artifacts: %w", err)
	}
	ids, err := pgx.CollectRows(locked, pgx.RowTo[string])
	if err != nil {
		return 0, "", fmt.Errorf("read locked unfilled artifact ids: %w", err)
	}
	if len(ids) == 0 {
		return 0, "", nil
	}

	tag, err := tx.Exec(ctx, `
		update artifacts a
		   set version_count = (
		         select count(*)::integer
		           from artifact_versions v
		          where v.artifact_id = a.id
		       )
		 where a.id = any($1::uuid[])
	`, ids)
	if err != nil {
		return 0, "", fmt.Errorf("fill a batch of artifacts.version_count: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, "", fmt.Errorf("commit an artifacts.version_count fill batch: %w", err)
	}
	return tag.RowsAffected(), ids[len(ids)-1], nil
}
