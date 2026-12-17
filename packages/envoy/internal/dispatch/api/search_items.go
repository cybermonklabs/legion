package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// searchItemsWorkerGap is the least time between the starts of two passes of the worker, so a
// stream of writes, each of whose commits notifies, is drained in batches rather than in a
// transaction for each write.
const searchItemsWorkerGap = time.Second

// searchItemsWorkerRetry is the first wait before the worker tries again after a read of its queue
// or a batch that failed, doubled at each failure in a row up to searchItemsWorkerRetryMax: the rows
// the queue holds are still owed a write, and no notification is owed for rows already queued.
const (
	searchItemsWorkerRetry    = time.Second
	searchItemsWorkerRetryMax = time.Minute
)

// RunSearchItemsWorker keeps search_items up to date with the writes of the five searched kinds:
// it drains the queue 20261201082432's triggers fill (store.DrainSearchItemsQueue) once at start,
// then on each notification on EventsChannel, at most once each searchItemsWorkerGap, and drains
// again at once while a batch comes back full, until ctx ends. A statement that queued a row
// notifies that channel at its commit (migration 20261217042201_search_items_queue_notify), as
// every commit that appends an event does, so the worker also wakes on events that queued nothing:
// each pass first reads whether the queue holds a row (store.SearchItemsQueued), which takes no
// lock, and drains only where it does. Between passes it sends no statement. The listener hub
// signals its wake after each LISTEN too (pglisten.Hub.Wake), so rows whose notification reached
// no process while the hub had no connection are drained then. The boot starts it in every process
// (cmd/dispatch/startup_store_loops.go).
//
// It takes no lease. Each batch takes, first in its own transaction, the one advisory lock every
// writer of search_items takes, the fill's batches too (store's lockSearchItemsQuery), so two
// processes' workers and the fill write the table one batch at a time, and each batch reads the
// live tables only once it holds the lock.
//
// A read or a batch that fails is logged and the queue rows stay, since they go only with a
// batch's commit, and the worker tries again after searchItemsWorkerRetry; ctx ending is how the
// loop stops and is no failure.
func RunSearchItemsWorker(ctx context.Context, database *store.Store) {
	duty.RunWoken(ctx, searchItemsWorker(database, searchItemsWake(database), clock.Real()))
}

// searchItemsWake is the worker's wake: the listener hub's wake on EventsChannel, the channel the
// queue's statement trigger notifies (migration 20261217042201_search_items_queue_notify).
// RunSearchItemsWorker and the tests that run its loop on the hub take it here, so a test of the
// wake reads the channel the worker listens on.
func searchItemsWake(database *store.Store) <-chan struct{} {
	return database.Pool.Wake(EventsChannel)
}

// searchItemsWorker is RunSearchItemsWorker's loop on wake, with its gap and its retries on c, so
// a test runs it on a wake it signals itself and a clock it moves.
func searchItemsWorker(database *store.Store, wake <-chan struct{}, c clock.Clock) duty.WokenLoop {
	retry := duty.Backoff{First: searchItemsWorkerRetry, Max: searchItemsWorkerRetryMax}
	return duty.WokenLoop{Wake: wake, MinGap: searchItemsWorkerGap, Clock: c, Pass: func(ctx context.Context) time.Time {
		if drainSearchItemsQueue(ctx, database) || ctx.Err() != nil {
			retry.Reset()
			return time.Time{}
		}
		return c.Now().Add(retry.Next())
	}}
}

// drainSearchItemsQueue reads whether the queue holds a row and, where it does, runs the worker's
// batches until one takes fewer than a full batch (store.SearchItemsQueueBatch), fails, or ctx
// ends. It reports whether the queue was drained: false where the read or a batch failed or ctx
// ended.
func drainSearchItemsQueue(ctx context.Context, database *store.Store) bool {
	queued, err := database.SearchItemsQueued(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch: the search items worker could not read its queue; it reads again at its retry", "error", err)
		}
		return false
	}
	if !queued {
		return true
	}
	for ctx.Err() == nil {
		taken, err := database.DrainSearchItemsQueue(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("dispatch: a search items worker batch failed; its queue rows wait for the worker's retry", "error", err)
			}
			return false
		}
		if taken < store.SearchItemsQueueBatch {
			return true
		}
	}
	return false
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
// boots.
const searchItemsFillRetry = 5 * time.Minute

// RunSearchItemsFill makes store.FillSearchItems' pass under searchItemsFillLease, and keeps
// trying for that lease until the fill's record reads done, whichever process finishes it. The boot
// starts it in the background (cmd/dispatch/startup_store_loops.go); this is the lease around it.
//
// Its loop is runLeasedFill's (api/leased_fill.go), for the reasons given there:
// duty.Exclusive makes one attempt, so the process that skipped tries again every
// searchItemsFillRetry, jittered; duty's loops tick for ever and gate on a period, and a pass made
// once in the life of a release has no period. A failure is logged and the process serves on,
// refusing a search of the present until a later try finishes the fill (searchItemsReady); ctx
// ending is no failure. The one failure it stops on for good is the fill's record not being there
// to read (store.ErrSearchItemsFillGone, progressRowGone): waiting brings neither the row nor its
// table back.
func RunSearchItemsFill(ctx context.Context, database *store.Store, leases duty.Leases) {
	runSearchItemsFillOn(ctx, clock.Real(), database, leases)
}

// runSearchItemsFillOn is RunSearchItemsFill with its wait between tries on c, so a test moves a
// fake to the next try.
func runSearchItemsFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases) {
	runLeasedFill(ctx, c, leases, searchItemsFillLease, fillLoop{
		fill:           database.FillSearchItems,
		done:           database.SearchItemsFillDone,
		retry:          searchItemsFillRetry,
		gone:           store.ErrSearchItemsFillGone,
		table:          "search_items_fill",
		failedLine:     "dispatch: the search items fill failed",
		doneFailedLine: "dispatch: reading whether the search items fill is finished failed",
		goneLine:       "dispatch: the search items fill has no record to keep its place in, so this process will not try to fill again",
	})
}

// bm25CountsFillPauseLines are the BM25 counts fill's own words for the pause it shares with the
// keyword fill (sessionanswers.Pause).
var bm25CountsFillPauseLines = sessionanswers.PauseLines{
	Paused:    "dispatch: BM25 count fill paused for slow answers reads",
	Continues: "dispatch: BM25 count fill continues",
}

// RunBM25CountsFill makes the BM25 counts fill's pass (store.FillBM25CountsWhen) under
// searchItemsFillLease, pausing before each batch while the answers reads latency times are slow
// (sessionanswers.Pause). The boot runs it on the search items fill's goroutine once
// RunSearchItemsFill returns, so it holds that fill's reservation and lease after that fill is done
// (cmd/dispatch/startup_store_loops.go).
//
// It takes nothing and writes nothing until serving closes, once the process listens and the
// registry of live server processes admitted it, as the keyword fill does (textversions'
// Config.Serving): its pause reads the answers reads this process serves, and a process the
// registry has not admitted serves none, so before then the pause would never hold the fill back.
// So it writes nothing in a process the registry refuses or still waits to admit. ctx ending
// before serving closes returns at once.
func RunBM25CountsFill(ctx context.Context, database *store.Store, leases duty.Leases, latency *sessionanswers.Latency, serving <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-serving:
	}
	runBM25CountsFillOn(ctx, clock.Real(), database, leases, latency)
}

// runBM25CountsFillOn is RunBM25CountsFill once the process serves, with its wait between tries
// and its pause on c; a nil latency pauses never. Before it takes the lease it reopens a finished
// fill whose stored counts carry another fingerprint (store.ReopenStaleBM25CountsFill), then reads
// whether the fill is done: a finished fill, the state of every boot after the first, takes no
// lease and writes no line. A failed reopen is logged and the boot goes on; the next boot tries it
// again.
func runBM25CountsFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, latency *sessionanswers.Latency) {
	var pause func(context.Context) error
	if latency != nil {
		pause = sessionanswers.Pause(latency, c.Now, c.Sleep, slog.Default(), bm25CountsFillPauseLines)
	}
	loop := fillLoop{
		fill:           func(ctx context.Context) (int64, error) { return database.FillBM25CountsWhen(ctx, pause) },
		done:           database.BM25CountsFillDone,
		retry:          searchItemsFillRetry,
		gone:           store.ErrBM25CountsFillGone,
		table:          "search_items_bm25_fill",
		failedLine:     "dispatch: BM25 count fill failed",
		doneFailedLine: "dispatch: reading BM25 count fill progress failed",
		goneLine:       "dispatch: BM25 count fill cannot read its progress row, or a table or function it uses is missing, so it cannot resume",
	}
	if _, err := database.ReopenStaleBM25CountsFill(ctx); err != nil {
		if ctx.Err() != nil || loop.progressRowGone(err) {
			return
		}
		slog.Error("dispatch: reopening the BM25 count fill for counts of another fingerprint failed", "error", err)
	}
	done, err := loop.done(ctx)
	if err != nil {
		if ctx.Err() != nil || loop.progressRowGone(err) {
			return
		}
		slog.Error(loop.doneFailedLine, "error", err)
	} else if done {
		return
	}
	runLeasedFill(ctx, c, leases, searchItemsFillLease, loop)
}
