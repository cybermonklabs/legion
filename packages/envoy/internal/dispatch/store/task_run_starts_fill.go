package store

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const taskRunStartsDocumentGroup = 128

func FillTaskRunStarts(ctx context.Context, pool *Pool) (int64, error) {
	filled, _, err := fillTaskRunStarts(ctx, pool, nil, nil)
	return filled, err
}

func FillReadableTaskRunStarts(ctx context.Context, pool *Pool) (int64, error) {
	rows, err := pool.Query(ctx, `
		select distinct v.artifact_id::text
		from artifact_versions v
		left join public.artifact_version_forms f on f.version_id = v.id
		where f.task_run_starts is null
		  and coalesce(octet_length(v.markdown), f.text_length, 0) > 0
		order by 1`)
	if err != nil {
		return 0, fmt.Errorf("find versions without task run starts: %w", err)
	}
	pending, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, fmt.Errorf("find versions without task run starts: %w", err)
	}
	if len(pending) == 0 {
		return 0, nil
	}
	var lastDeferred string
	deferUnreadable := func(version versions.TaskRunStartsCursor, err error) {
		if version.ArtifactID != lastDeferred {
			logged := slog.AnyValue(err)
			if class := pmdoc.RefusalClass(err); class != "" {
				logged = slog.StringValue(class)
			}
			slog.Error("dispatch: defer task run starts for an unreadable version", "artifact", version.ArtifactID, "version", version.Number, "error", logged)
			lastDeferred = version.ArtifactID
		}
	}
	var filled int64
	var planCount int
	for group := range slices.Chunk(pending, taskRunStartsDocumentGroup) {
		written, plans, err := fillTaskRunStarts(ctx, pool, group, deferUnreadable)
		filled += written
		planCount += plans
		if err != nil {
			return filled, err
		}
	}
	slog.Info("dispatch: found plan task histories", "documents", planCount)
	return filled, nil
}

func fillTaskRunStarts(ctx context.Context, pool *Pool, documents []string, deferUnreadable func(versions.TaskRunStartsCursor, error)) (int64, int, error) {
	var plans []string
	if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		if documents != nil {
			plans, err = versions.FindTaskRunPlanHistoriesFor(ctx, tx, documents, deferUnreadable != nil)
		} else {
			plans, err = versions.FindTaskRunPlanHistories(ctx, tx, "", deferUnreadable != nil)
		}
		return err
	}); err != nil {
		return 0, 0, err
	}
	if documents == nil {
		slog.Info("dispatch: found plan task histories", "documents", len(plans))
	}
	var filled int64
	var after versions.TaskRunStartsCursor
	for {
		var next versions.TaskRunStartsCursor
		var written int64
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			if documents != nil {
				next, written, err = versions.FillTaskRunStartsBatchFor(ctx, tx, after, documents, plans, deferUnreadable)
			} else {
				next, written, err = versions.FillTaskRunStartsBatch(ctx, tx, after, "", plans, deferUnreadable)
			}
			return err
		})
		if isDeadlock(err) {
			slog.Info("dispatch: task_run_starts fill batch was ended by a deadlock, running the batch again", "artifact", after.ArtifactID, "version", after.Number)
			continue
		}
		if err != nil {
			return filled, len(plans), fmt.Errorf("fill task run starts after version %d of document %q: %w", after.Number, after.ArtifactID, err)
		}
		if next.ArtifactID == "" {
			return filled, len(plans), nil
		}
		filled += written
		after = next
	}
}
