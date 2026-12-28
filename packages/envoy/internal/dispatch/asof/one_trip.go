package asof

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// SendBatchInOneTrip sends the batch as inner does under a context that carries no cut. Under a cut
// it sends the batch as SendBatch does, each statement in a round trip of its own.
func (d decorator) SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	if _, ok := CutFrom(ctx); !ok || batch.Len() == 0 {
		return d.inner.SendBatchInOneTrip(ctx, batch)
	}
	return d.SendBatch(ctx, undescribed(batch))
}

func (t *cutTx) SendBatchInOneTrip(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return t.SendBatch(ctx, undescribed(batch))
}

// undescribed is batch with each statement in pgx.QueryExecModeExec, which wins over the mode that
// boundArgs puts before it. The mode of boundArgs describes a text before its first run on a
// connection, and each cut is a new text, so each statement would take a second round trip.
func undescribed(batch *pgx.Batch) *pgx.Batch {
	sent := &pgx.Batch{QueuedQueries: make([]*pgx.QueuedQuery, len(batch.QueuedQueries))}
	for i, queued := range batch.QueuedQueries {
		sent.QueuedQueries[i] = &pgx.QueuedQuery{
			SQL: queued.SQL, Arguments: append([]any{pgx.QueryExecModeExec}, queued.Arguments...), Fn: queued.Fn,
		}
	}
	return sent
}
