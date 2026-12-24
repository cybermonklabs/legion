package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func FillTaskRunStarts(ctx context.Context, pool *Pool) (int64, error) {
	var filled int64
	var after versions.TaskRunStartsCursor
	for {
		var next versions.TaskRunStartsCursor
		var written int64
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			next, written, err = versions.FillTaskRunStartsBatch(ctx, tx, after, "")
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
