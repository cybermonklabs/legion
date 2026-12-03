package store

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

// VersionCountFillBatch is how many unfilled artifacts one statement of FillVersionCounts fills.
const VersionCountFillBatch = 1000

// FillVersionCounts fills artifacts.version_count (migration 20261203071000) for artifacts stored
// before the column and its triggers went live, returning how many rows it filled. Boot runs it
// after Migrate and before the server listens (cmd/dispatch/main.go).
//
// Each batch is one update of up to VersionCountFillBatch rows whose count is null, which sets
// each to its artifact's count of versions and keeps `version_count is null` in its filter. It
// takes no row lock but its update's (api/lock_level_test.go, TestNoForUpdateOnOwnerTables). A
// version write counts a null row itself (the migration's triggers: `coalesce(version_count +
// delta, count(*))`) and holds the row until it commits, so the fill's update waits on that row
// and then finds it filled and passes it by: a write the fill's count missed adds its delta to
// the filled count, and one it counted finds the row filled. A write that rolls back leaves the
// row null, and the update then counts it.
//
// The batches walk the artifacts in id order, each after the last id of the batch before it, so
// the fill reads each unfilled row once rather than every filled one again at each batch. Once
// the walk reaches the end, the fill reads whether a null row is left, and walks again only then.
func FillVersionCounts(ctx context.Context, pool *Pool) (int64, error) {
	var filled, batches int64
	for {
		var remaining bool
		if err := pool.QueryRow(ctx, `select exists (select 1 from artifacts where version_count is null)`).Scan(&remaining); err != nil {
			return filled, fmt.Errorf("check unfilled artifacts.version_count: %w", err)
		}
		if !remaining {
			if filled > 0 {
				slog.Info("dispatch: artifacts.version_count fill finished", "rows", filled, "batches", batches)
			}
			return filled, nil
		}
		var after *string
		for {
			rows, last, err := fillVersionCountsBatch(ctx, pool, after)
			if err != nil {
				return filled, err
			}
			if last == "" {
				break
			}
			filled += rows
			batches++
			after = &last
			slog.Info("dispatch: artifacts.version_count fill committed a batch", "rows", rows, "filled", filled, "batches", batches)
		}
	}
}

// fillVersionCountsBatch fills the count of up to VersionCountFillBatch null artifacts whose id
// comes after after (every id where after is nil), returning the number of rows it wrote and the
// last id the batch read, "" when no null artifact follows after.
func fillVersionCountsBatch(ctx context.Context, pool *Pool, after *string) (int64, string, error) {
	var (
		listed pgx.Rows
		err    error
	)
	if after == nil {
		listed, err = pool.Query(ctx, `
			select id::text
			  from artifacts
			 where version_count is null
			 order by id
			 limit $1
		`, VersionCountFillBatch)
	} else {
		listed, err = pool.Query(ctx, `
			select id::text
			  from artifacts
			 where version_count is null
			   and id > $1::uuid
			 order by id
			 limit $2
		`, *after, VersionCountFillBatch)
	}
	if err != nil {
		return 0, "", fmt.Errorf("read a batch of unfilled artifacts: %w", err)
	}
	ids, err := pgx.CollectRows(listed, pgx.RowTo[string])
	if err != nil {
		return 0, "", fmt.Errorf("read unfilled artifact ids: %w", err)
	}
	if len(ids) == 0 {
		return 0, "", nil
	}
	tag, err := pool.Exec(ctx, versionCountFillStatement, ids)
	if err != nil {
		return 0, "", fmt.Errorf("fill a batch of artifacts.version_count: %w", err)
	}
	return tag.RowsAffected(), ids[len(ids)-1], nil
}

// versionCountFillStatement sets the count of each artifact of $1 whose count is still null to
// its count of versions, and passes by a row a version write filled while the statement waited
// for it.
const versionCountFillStatement = `
		update artifacts a
		   set version_count = (
		         select count(*)::integer
		           from artifact_versions v
		          where v.artifact_id = a.id
		       )
		 where a.id = any($1::uuid[])
		   and a.version_count is null
	`
