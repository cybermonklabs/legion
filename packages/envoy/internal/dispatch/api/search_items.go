package api

import (
	"cmp"
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// searchItemsWorkerInterval is how often the worker drains search_items_queue. A second, so that a
// write reaches search_items within two seconds at p95: a tick at most and the batch after it.
const searchItemsWorkerInterval = time.Second

// RunSearchItemsWorker keeps search_items up to date with the writes of the five searched kinds:
// every searchItemsWorkerInterval it drains the queue 20261201082432's triggers fill
// (store.DrainSearchItemsQueue), and drains again at once after a full store.SearchItemsQueueBatch,
// until ctx ends. Every process whose roles include worker starts it (cmd/dispatch/roles.go).
//
// It polls rather than waking on a notification because no trigger notifies: inside a person's
// transaction the trigger writes at most one queue row and nothing else, so the poll is what finds
// the row. An idle tick costs one short transaction that takes the queue's empty head.
//
// It takes no lease. Each batch takes, first in its own transaction, the one advisory lock every
// writer of search_items takes, the fill's batches too (store's lockSearchItemsQuery), so two
// processes' workers and the fill write the table one batch at a time, and each batch reads the
// live tables only once it holds the lock.
//
// A failed batch is logged at ERROR; its rows are deleted only on commit, so they wait for the
// next tick. Cancellation is not a failure.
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
// (store.SearchItemsQueueBatch), fails, or ctx ends. The server's database holds the head's
// schema (versions.HeadForm).
func drainSearchItemsQueue(ctx context.Context, database *store.Store) {
	for ctx.Err() == nil {
		taken, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm)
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
// Lower case and hyphenated, as every other lease name is (cmd/dispatch/roles.go lists them).
const searchItemsFillLease = "search-items-fill"

// searchItemsFillRetry is the default wait before trying for the lease again after a try that
// neither finished the fill nor ran at all, for the reason embeddingProjectKeyFillRetry gives:
// a holder that dies mid-pass costs the fill that wait rather than lasting until something next
// boots. A zero retry uses it. A nonzero retry, which only a test sets (the server's
// DISPATCH_TEST_LEASE_INTERVAL), replaces that wait before jitter.
const searchItemsFillRetry = 5 * time.Minute

// RunSearchItemsFill makes store.FillSearchItems' pass under searchItemsFillLease, and keeps
// trying for that lease until the fill's record reads done, whichever process finishes it. The boot
// starts it in the background (cmd/dispatch/startup_store_loops.go); this is the lease around it.
//
// Its loop is runLeasedFill's (api/leased_fill.go), for the reasons given there:
// duty.Exclusive makes one attempt, so the process that skipped tries again after a wait,
// jittered; duty's loops tick for ever and gate on a period, and a pass made once in the life of a
// release has no period. A zero retry uses searchItemsFillRetry. A nonzero retry, which only a
// test sets (the server's DISPATCH_TEST_LEASE_INTERVAL), replaces that wait before jitter. A
// failure is logged and the process serves on, refusing a search of the present until a later try
// finishes the fill (searchItemsReady); ctx ending is no failure. The one failure it stops on for
// good is the fill's record not being there to read (store.ErrSearchItemsFillGone,
// progressRowGone): waiting brings neither the row nor its table back.
//
// store.Store.FillSearchItems resumes from its saved position under the worker's transaction
// lock. It starts every pass and every kind at one item so a worker need not wait behind an
// unmeasured batch.
func RunSearchItemsFill(ctx context.Context, database *store.Store, leases duty.Leases, retry time.Duration) {
	runSearchItemsFillOn(ctx, clock.Real(), database, leases, retry)
}

// runSearchItemsFillOn is RunSearchItemsFill with its wait between tries on c, so a test moves a
// fake to the next try.
func runSearchItemsFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, retry time.Duration) {
	retry = cmp.Or(retry, searchItemsFillRetry)
	runLeasedFill(ctx, c, leases, searchItemsFillLease, fillLoop{
		fill:           database.FillSearchItems,
		done:           database.SearchItemsFillDone,
		retry:          retry,
		gone:           store.ErrSearchItemsFillGone,
		table:          "search_items_fill",
		failedLine:     "dispatch: the search items fill failed",
		doneFailedLine: "dispatch: reading whether the search items fill is finished failed",
		goneLine:       "dispatch: the search items fill has no record to keep its place in, so this process will not try to fill again",
	})
}
