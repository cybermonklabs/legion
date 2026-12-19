package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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

// untilServing waits for serving to close and answers true, or answers false once ctx ends first:
// the wait of a pass whose pause reads the answers reads this process serves
// (RunSearchItemsRefresh).
func untilServing(ctx context.Context, serving <-chan struct{}) bool {
	select {
	case <-ctx.Done():
		return false
	case <-serving:
		return true
	}
}

// answersPause is the pause a paced pass asks before each batch: sessionanswers.Pause on latency,
// on c and in lines' words, or one that never waits where latency is nil.
func answersPause(c clock.Clock, latency *sessionanswers.Latency, lines sessionanswers.PauseLines) func(context.Context) error {
	if latency == nil {
		return func(context.Context) error { return nil }
	}
	return sessionanswers.Pause(latency, c.Now, c.Sleep, slog.Default(), lines)
}

// searchItemsRefreshPauseLines are the search items refresh's own words for the pause it shares
// with the keyword fill (sessionanswers.Pause).
var searchItemsRefreshPauseLines = sessionanswers.PauseLines{
	Paused:    "dispatch: the search items refresh paused for slow answers reads",
	Continues: "dispatch: the search items refresh continues",
}

// RunSearchItemsRefresh makes the search items refresh's pass (store.RefreshSearchItemsWhen) under
// searchItemsFillLease, pausing before each batch while the answers reads are slow and resting
// after each as long as it took, since each row it rewrites costs the database an entry in every
// index on search_items. The boot runs it on the search items fill's goroutine once
// RunSearchItemsFill returns, so it holds the same reservation and lease
// (cmd/dispatch/startup_store_loops.go).
//
// It takes nothing and writes nothing until serving closes, once the process listens and the
// registry of live server processes admitted it, as the keyword fill does (textversions'
// Config.Serving): its pause reads the answers reads this process serves, and a process the
// registry has not admitted serves none, so before then the pause would never hold the refresh
// back. ctx ending before serving closes returns at once. A search of the present never waits for
// it (searchItemsReady reads the fill alone).
func RunSearchItemsRefresh(ctx context.Context, database *store.Store, leases duty.Leases, latency *sessionanswers.Latency, serving <-chan struct{}) {
	if untilServing(ctx, serving) {
		runSearchItemsRefreshOn(ctx, clock.Real(), database, leases, latency)
	}
}

// runSearchItemsRefreshOn is RunSearchItemsRefresh once the process serves, with its wait between
// tries and its pause on c; a nil latency pauses never, and the refresh still rests after each
// batch. A finished refresh, the state of every boot after the pass, takes no lease and writes no
// line.
func runSearchItemsRefreshOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, latency *sessionanswers.Latency) {
	pause := answersPause(c, latency, searchItemsRefreshPauseLines)
	loop := fillLoop{
		fill:           func(ctx context.Context) (int64, error) { return database.RefreshSearchItemsWhen(ctx, pause) },
		done:           database.SearchItemsRefreshDone,
		retry:          searchItemsFillRetry,
		gone:           store.ErrSearchItemsRefreshGone,
		table:          "search_items_refresh",
		failedLine:     "dispatch: the search items refresh failed",
		doneFailedLine: "dispatch: reading whether the search items refresh is finished failed",
		goneLine:       "dispatch: the search items refresh has no record to keep its place in, so this process will not try to refresh again",
	}
	loop.runLeasedUnlessDone(ctx, c, leases, searchItemsFillLease)
}
