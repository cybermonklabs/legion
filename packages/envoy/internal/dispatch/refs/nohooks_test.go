//go:build !testhooks

package refs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func BacklinkCounts(
	ctx context.Context,
	q BatchQueryer,
	who model.Actor,
	toKind string,
	ids []string,
	excludeKinds []string,
) (map[string]int, error) {
	counts := make(map[string]int, len(ids))
	if len(ids) == 0 {
		return counts, nil
	}
	if who.Viewer == nil {
		who.Viewer = model.ServerViewer
	}
	statement, args, err := backlinkCountStatement(ctx, who, toKind, ids, excludeKinds)
	if err != nil {
		return nil, err
	}
	batch := &pgx.Batch{}
	queueCountStatement(batch, toKind, statement, args, counts)
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	return counts, nil
}
