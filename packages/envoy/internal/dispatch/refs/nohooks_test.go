//go:build !testhooks

package refs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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
	batch := &pgx.Batch{}
	if err := QueueBacklinkCounts(ctx, batch, who, toKind, ids, excludeKinds, counts); err != nil {
		return nil, err
	}
	if batch.Len() == 0 {
		return counts, nil
	}
	if err := q.SendBatch(ctx, batch).Close(); err != nil {
		return nil, err
	}
	return counts, nil
}
