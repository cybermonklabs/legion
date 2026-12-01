package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// searchItemsWorkerInterval is how often the worker drains search_items_queue. A second, so that a
// write reaches search_items within the two seconds at p95 INFRA-7142's RT2 gives it, a tick at
// most and the batch after it. It is a variable only so a test could change it; a deployment
// never does.
var searchItemsWorkerInterval = time.Second

// RunSearchItemsWorker keeps search_items up to date with the writes of the five searched kinds:
// every searchItemsWorkerInterval it drains the queue 20261201082432's triggers fill
// (store.DrainSearchItemsQueue), and drains again at once while a batch comes back full, until ctx
// ends. The boot starts it in every process (cmd/dispatch/main.go).
//
// It polls rather than waking on a notification because no trigger notifies: inside a person's
// transaction the trigger writes one queue row and nothing else (INFRA-7142's RT2), so the poll is
// what finds the row. An idle tick costs one short transaction that takes the queue's empty head.
//
// It takes no lease. Each batch takes, first in its own transaction, the one advisory lock every
// writer of search_items takes, the fill's batches too (store's lockSearchItemsQuery), so two
// processes' workers and the fill write the table one batch at a time, and each batch reads the
// live tables only once it holds the lock.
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

// searchItemsFillLease names the lease the one pass of the search items fill runs under, so one
// process of a roll fills and the other skips: two would walk the same keyset, each batch of the
// second waiting on the shared lock behind the first's and writing nothing the first had not.
// Lower case and hyphenated, as every other lease name is (they are listed in
// store.LeasePoolSize's comment).
const searchItemsFillLease = "search-items-fill"

// searchItemsFillRetry is how long a process waits before trying for the lease again after a try
// that neither finished the fill nor ran at all, for the reason embeddingProjectKeyFillRetry gives:
// a holder that dies mid-pass costs the fill that wait rather than lasting until something next
// boots. It is a variable only so a test can drive the retry without waiting five minutes.
var searchItemsFillRetry = 5 * time.Minute

// RunSearchItemsFill makes store.FillSearchItems' pass under searchItemsFillLease, and keeps
// trying for that lease until the fill's record reads done, whichever process finishes it. The boot
// starts it in the background (cmd/dispatch/main.go); this is the lease around it.
//
// It is RunEmbeddingProjectKeyFill's loop, for the reasons that function gives: duty.Exclusive
// makes one attempt, so the process that skipped tries again every searchItemsFillRetry, jittered;
// duty's loops tick for ever and gate on a period, and a pass made once in the life of a release
// has no period. A failure is logged and the process serves on, since nothing in this release
// reads the table; ctx ending is no failure. The one failure it stops on for good is the fill's
// record not being there to read (searchItemsFillGone).
func RunSearchItemsFill(ctx context.Context, database *store.Store, leases duty.Leases) {
	for {
		finished, gone := false, false
		duty.Exclusive(ctx, nil, leases, searchItemsFillLease, time.Time{}, 0, func(ctx context.Context) {
			// Every batch before the one that failed is committed and the cursor records it, so
			// the rows on the failure line are what the next try does not write again.
			written, err := database.FillSearchItems(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				if gone = searchItemsFillGone(err); gone {
					return
				}
				slog.Error("dispatch: the search items fill failed", "error", err, "rows", written)
				return
			}
			finished = true
		})
		if finished || gone || ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(duty.Jittered(searchItemsFillRetry)):
		}
		// Another process may have finished it meanwhile: one row read, and no lease taken.
		done, err := database.SearchItemsFillDone(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if searchItemsFillGone(err) {
				return
			}
			slog.Error("dispatch: reading whether the search items fill is finished failed", "error", err)
			continue
		}
		if done {
			return
		}
	}
}

// searchItemsFillGone answers whether err is the fill's record not being there to read
// (store.ErrSearchItemsFillGone), and writes the line that says so when it is, in place of the
// failure's own line. Waiting brings neither the row nor its table back, so it is a reason to
// stop, as progressRowGone is for the embeddings fill.
func searchItemsFillGone(err error) bool {
	if !errors.Is(err, store.ErrSearchItemsFillGone) {
		return false
	}
	slog.Error("dispatch: the search items fill has no record to keep its place in, so this process will not try to fill again",
		"error", err, "table", "search_items_fill")
	return true
}
