package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const searchItemsWorkerGap = time.Second

const (
	searchItemsWorkerRetry    = time.Second
	searchItemsWorkerRetryMax = time.Minute
)

// RunSearchItemsWorker keeps search_items up to date with the writes of the five searched kinds:
// it drains the queue 20261201082432's triggers fill (store.DrainSearchItemsQueue) once at start,
// then on each signal of wake, a wake on EventsChannel, at most once each searchItemsWorkerGap, and
// drains again at once while a batch comes back full, until ctx ends. A statement that queued a row
// notifies that channel at its commit (migration 20261222175301_search_items_queue_notify), as
// every commit that appends an event does, so the worker also wakes on events that queued nothing:
// each pass first reads whether the queue holds a row (store.SearchItemsQueued), which takes no
// lock, and drains only where it does. Between passes it sends no statement. The boot registers
// wake on the process's listener hub before the hub runs (cmd/dispatch's configureWakes), and the
// hub signals it after each LISTEN too (pglisten.Hub.Wake), so rows whose notification reached no
// process while the hub had no connection are drained then. Every process whose roles include
// worker starts it (cmd/dispatch/roles.go).
//
// It takes no lease. Each batch takes, first in its own transaction, the one advisory lock every
// writer of search_items takes, the fill's batches too (store's lockSearchItemsQuery), so two
// processes' workers and the fill write the table one batch at a time, and each batch reads the
// live tables only once it holds the lock.
//
// A read or a batch that fails is logged and the queue rows stay, since they go only with a
// batch's commit, and the worker tries again after searchItemsWorkerRetry; ctx ending is how the
// loop stops and is no failure.
func RunSearchItemsWorker(ctx context.Context, database *store.Store, wake <-chan struct{}) {
	duty.RunWoken(ctx, searchItemsWorker(database, wake, clock.Real()))
}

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
		taken, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm)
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

const searchItemsFillLease = "search-items-fill"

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

var bm25CountsFillPauseLines = sessionanswers.PauseLines{
	Paused:    "dispatch: BM25 count fill paused for slow answers reads",
	Continues: "dispatch: BM25 count fill continues",
}

// RunBM25CountsFill makes the BM25 counts fill's pass (store.FillBM25CountsWhen) under
// searchItemsFillLease, pausing before each batch while the answers reads latency times are slow
// (sessionanswers.Pause). The boot runs it in a process whose roles include api, on a lease caller
// of its own, once the search items fill has finished (RunBM25CountsFillAfterSearchItems).
//
// It takes nothing and writes nothing until serving closes, once the process listens and the
// registry of live server processes admitted it, as the keyword fill does (textversions'
// Config.Serving): its pause reads the answers reads this process serves, and a process the
// registry has not admitted serves none, so before then the pause would never hold the fill back.
// So it writes nothing in a process the registry refuses or still waits to admit. ctx ending
// before serving closes returns at once.
func RunBM25CountsFill(ctx context.Context, database *store.Store, leases duty.Leases, latency *sessionanswers.Latency, serving <-chan struct{}, retry time.Duration) {
	select {
	case <-ctx.Done():
		return
	case <-serving:
	}
	runBM25CountsFillOn(ctx, clock.Real(), database, leases, latency, retry)
}

// RunBM25CountsFillAfterSearchItems runs RunBM25CountsFill once the search items fill's record
// reads done, reading it every retry (searchItemsFillRetry when retry is zero), and the pass tries
// the lease again after the same retry. The two fills share searchItemsFillLease, and a BM25 pass
// that took it first would hold it through its pauses while search answers
// SEARCH_ITEMS_NOT_FILLED until the search items fill takes it. A record that is not there to read
// (store.ErrSearchItemsFillGone) stops it for good without a pass, as it stops RunSearchItemsFill:
// waiting brings neither the row nor its table back, so that fill never reads done.
func RunBM25CountsFillAfterSearchItems(ctx context.Context, database *store.Store, leases duty.Leases, latency *sessionanswers.Latency, serving <-chan struct{}, retry time.Duration) {
	retry = cmp.Or(retry, searchItemsFillRetry)
	if awaitSearchItemsFill(ctx, clock.Real(), database, retry) {
		RunBM25CountsFill(ctx, database, leases, latency, serving, retry)
	}
}

func awaitSearchItemsFill(ctx context.Context, c clock.Clock, database *store.Store, retry time.Duration) bool {
	for {
		done, err := database.SearchItemsFillDone(ctx)
		switch {
		case ctx.Err() != nil:
			return false
		case done:
			return true
		case errors.Is(err, store.ErrSearchItemsFillGone):
			slog.Error("dispatch: the search items fill has no record to read, so this process will not run the BM25 count fill",
				"error", err, "progress_table", "search_items_fill")
			return false
		case err != nil:
			slog.Warn("dispatch: BM25 count fill could not read whether the search items fill is done", "error", err)
		default:
			slog.Info("dispatch: BM25 count fill waits for the search items fill to finish")
		}
		if c.Sleep(ctx, duty.Jittered(retry)) != nil {
			return false
		}
	}
}

func runBM25CountsFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, latency *sessionanswers.Latency, retry time.Duration) {
	var pause func(context.Context) error
	if latency != nil {
		pause = sessionanswers.Pause(latency, c.Now, c.Sleep, slog.Default(), bm25CountsFillPauseLines)
	}
	loop := fillLoop{
		fill:           func(ctx context.Context) (int64, error) { return database.FillBM25CountsWhen(ctx, pause) },
		done:           database.BM25CountsFillDone,
		retry:          cmp.Or(retry, searchItemsFillRetry),
		gone:           store.ErrBM25CountsFillGone,
		table:          "search_items_bm25_terms_fill",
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

const searchWordCountsFillLease = "search-word-counts-fill"

const searchWordCountsFillInterval = time.Minute

const searchWordCountsListEmptyLine = "dispatch: no project is on the search word counts' list, so the triggers keep every project's counts"

// RunSearchWordCountsFill walks search_items for the search word counts
// (store.FillSearchWordCounts) whenever a project is on their list, under
// searchWordCountsFillLease, so one process of a roll walks, and looks again every
// interval (searchWordCountsFillInterval when interval is zero), jittered, until ctx ends: the
// migration lists every project once, and a recount by hand or a statement that finds a count wrong
// lists one while the server runs. A look takes no lease. It walks only once the search items fill
// reads done (store.SearchItemsFillDone): until then a search of the present refuses, and a walk
// beside the fill would add its batches to the ones a worker batch already waits behind. It writes searchWordCountsListEmptyLine on the first
// look that finds the list empty, at its start and after each walk, with how many times in all a
// statement listed a project again, both from one statement (store.SearchWordCountsOwed), so the one
// line says that the triggers keep every project's counts and whether a statement has ever found one
// of them wrong.
//
// The boot runs it on the goroutine of RunSearchItemsFill, once that loop has returned, and on that
// fill's reservation of the lease pool (cmd/dispatch/startup_store_loops.go), so the two never hold
// a connection of the pool at once, and the pool needs no connection more for it. It can walk while
// a process whose roles include api runs the BM25 counts fill: both take the search items lock for
// one bounded batch at a time, so a worker batch can wait behind one batch of each.
//
// A failed walk is logged and the next look tries again from the cursors its committed batches
// left; ctx ending is no failure. It stops for good where the search items fill's record is gone
// (store.ErrSearchItemsFillGone), which that fill's own loop has logged: search refuses for as long
// as it is gone, and waiting does not bring it back.
func RunSearchWordCountsFill(ctx context.Context, database *store.Store, leases duty.Leases, interval time.Duration) {
	runSearchWordCountsFillOn(ctx, clock.Real(), database, leases, interval)
}

func runSearchWordCountsFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, interval time.Duration) {
	interval = cmp.Or(interval, searchWordCountsFillInterval)
	sayEmpty := true
	warned := map[string]int{}
	for {
		done, err := database.SearchItemsFillDone(ctx)
		var listed bool
		var relists int64
		if err == nil && done {
			listed, relists, err = database.SearchWordCountsOwed(ctx)
		}
		switch {
		case ctx.Err() != nil, errors.Is(err, store.ErrSearchItemsFillGone):
			return
		case err != nil:
			slog.Error("dispatch: the search word counts walk could not read whether it is owed", "error", err)
		case !done:
		case listed:
			sayEmpty = true
			duty.Exclusive(ctx, nil, leases, searchWordCountsFillLease, time.Time{}, 0, func(ctx context.Context) {
				rows, err := database.FillSearchWordCounts(ctx, warned)
				if err != nil && ctx.Err() == nil {
					slog.Error("dispatch: the search word counts walk failed", "error", err, "rows", rows)
				}
			})
		case sayEmpty:
			sayEmpty = false
			slog.Info(searchWordCountsListEmptyLine, "relists", relists)
		}
		if c.Sleep(ctx, duty.Jittered(interval)) != nil {
			return
		}
	}
}
