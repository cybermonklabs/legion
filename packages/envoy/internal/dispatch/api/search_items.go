package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// searchItemsWorkerInterval is how often the worker drains search_items_queue. A second, so that a
// write reaches search_items within two seconds at p95: a tick at most and the batch after it.
const searchItemsWorkerInterval = time.Second

// RunSearchItemsWorker keeps search_items up to date with the writes of the five searched kinds:
// every searchItemsWorkerInterval it drains the queue 20261201082432's triggers fill
// (store.DrainSearchItemsQueue), and drains again at once while a batch comes back full, until ctx
// ends. The boot starts it in every process (cmd/dispatch/startup_store_loops.go).
//
// It polls rather than waking on a notification because no trigger notifies: inside a person's
// transaction the trigger writes at most one queue row and nothing else, so the poll is what finds
// the row. An idle tick costs one short transaction that takes the queue's empty head.
//
// It takes no lease. Each batch takes the transaction lock before reading
// (store's lockSearchItemsQuery). Workers write one batch at a time.
//
// A batch that fails is logged and its queue rows stay for the next tick, since they go only with
// the batch's commit; ctx ending is how the loop stops and is no failure.
func RunSearchItemsWorker(ctx context.Context, database *store.Store) {
	tick := time.NewTicker(searchItemsWorkerInterval)
	defer tick.Stop()
	for {
		drainSearchItemsQueue(ctx, database)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// drainSearchItemsQueue runs the worker's batches until one takes fewer than a full batch
// (store.SearchItemsQueueBatch), fails, or ctx ends.
func drainSearchItemsQueue(ctx context.Context, database *store.Store) {
	for ctx.Err() == nil {
		taken, err := database.DrainSearchItemsQueue(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("dispatch: a search items worker batch failed; its queue rows wait for the next tick", "error", err)
			}
			return
		}
		if taken < store.SearchItemsQueueBatch {
			return
		}
	}
}
