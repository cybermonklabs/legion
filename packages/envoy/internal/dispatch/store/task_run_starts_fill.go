package store

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func FillTaskRunStarts(ctx context.Context, pool *Pool) (int64, error) {
	return fillTaskRunStarts(ctx, pool, nil)
}

func FillReadableTaskRunStarts(ctx context.Context, pool *Pool) (int64, error) {
	var pending bool
	if err := pool.QueryRow(ctx, `
		select exists (
			select 1 from artifact_versions v
			left join public.artifact_version_forms f on f.version_id = v.id
			where f.task_run_starts is null
			  and coalesce(octet_length(v.markdown), f.text_length, 0) > 0
		)`).Scan(&pending); err != nil {
		return 0, fmt.Errorf("find versions without task run starts: %w", err)
	}
	if !pending {
		return 0, nil
	}
	var lastDeferred string
	return fillTaskRunStarts(ctx, pool, func(version versions.TaskRunStartsCursor, err error) {
		if version.ArtifactID != lastDeferred {
			logged := slog.AnyValue(err)
			if class := pmdoc.RefusalClass(err); class != "" {
				logged = slog.StringValue(class)
			}
			slog.Error("dispatch: defer task run starts for an unreadable version", "artifact", version.ArtifactID, "version", version.Number, "error", logged)
			lastDeferred = version.ArtifactID
		}
	})
}

func fillTaskRunStarts(ctx context.Context, pool *Pool, deferUnreadable func(versions.TaskRunStartsCursor, error)) (int64, error) {
	var plans []string
	if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		plans, err = versions.FindTaskRunPlanHistories(ctx, tx, "", deferUnreadable != nil)
		return err
	}); err != nil {
		return 0, err
	}
	slog.Info("dispatch: found plan task histories", "documents", len(plans))
	var filled int64
	var after versions.TaskRunStartsCursor
	for {
		var next versions.TaskRunStartsCursor
		var written int64
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			next, written, err = versions.FillTaskRunStartsBatch(ctx, tx, after, "", plans, deferUnreadable)
			return err
		}); err != nil {
			return filled, fmt.Errorf("fill task run starts after version %d of document %q: %w", after.Number, after.ArtifactID, err)
		}
		if next.ArtifactID == "" {
			return filled, nil
		}
		filled += written
		after = next
	}
}
