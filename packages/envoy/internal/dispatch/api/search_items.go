package api

import (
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
// process while the hub had no connection are drained then. The boot starts it in every process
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
// duty.Exclusive makes one attempt, so the process that skipped tries again every
// searchItemsFillRetry, jittered; duty's loops tick for ever and gate on a period, and a pass made
// once in the life of a release has no period. A failure is logged and the process serves on,
// refusing a search of the present until a later try finishes the fill (searchItemsReady); ctx
// ending is no failure. The one failure it stops on for good is the fill's record not being there
// to read (store.ErrSearchItemsFillGone, progressRowGone): waiting brings neither the row nor its
// table back.
//
// store.Store.FillSearchItems resumes from its saved position under the worker's transaction
// lock. It starts every pass and every kind at one item so a worker need not wait behind an
// unmeasured batch.
func RunSearchItemsFill(ctx context.Context, database *store.Store, leases duty.Leases) {
	runSearchItemsFillOn(ctx, clock.Real(), database, leases)
}

func runSearchItemsFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases) {
	runLeasedFill(ctx, c, leases, searchItemsFillLease, fillLoop{
		fill:           database.FillSearchItems,
		done:           func(ctx context.Context) (bool, error) { return store.SearchItemsFillDone(ctx, database.Pool) },
		retry:          searchItemsFillRetry,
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

// searchWordCountsFillLease names the lease a walk of the search word counts runs under, so one
// process of a roll walks and the other skips: two would read the same batches, each batch of the
// second waiting on the search items lock behind the first's and counting nothing the first had
// not. Lower case and hyphenated, as every other lease name is (store.LeasePoolSize's comment).
const searchWordCountsFillLease = "search-word-counts-fill"

// searchWordCountsFillInterval is how often a process looks for a project on the search word
// counts' list: the migration lists every project once, and a recount by hand
// (store.RecountSearchWordCounts) lists one while the server runs, which is walked within this
// long, without a restart. A look costs two reads of one row each, a third where it writes
// searchWordCountsListEmptyLine, and takes no lease.
const searchWordCountsFillInterval = time.Minute

// searchWordCountsListEmptyLine is the line the loop writes on the first look that finds the search
// items fill done and no project on the counts' list, once it starts and again after each look that
// found one listed, so the end of a walk is followed by it within a look. It carries relists, how
// many times in all a statement has listed a project again for a count it found wrong
// (store.SearchWordCountsRelists), so the one line says both that the triggers keep every project's
// counts and whether a statement has ever found one of them wrong.
const searchWordCountsListEmptyLine = "dispatch: no project is on the search word counts' list, so the triggers keep every project's counts"

// RunSearchWordCountsFill walks search_items for the search word counts
// (store.FillSearchWordCounts) whenever a project is on their list, under
// searchWordCountsFillLease, and looks again every searchWordCountsFillInterval, jittered, until
// ctx ends. It walks only once the search items fill reads done (store.SearchItemsFillDone): until
// then a search of the present refuses, and a walk beside the fill would add its batches to the
// ones a worker batch already waits behind. It writes searchWordCountsListEmptyLine when it finds
// the list empty, at its start and after a walk.
//
// The boot runs it on the goroutine of RunSearchItemsFill, once that loop and then RunBM25CountsFill
// have returned, and on that fill's reservation of the lease pool
// (cmd/dispatch/startup_store_loops.go): it starts only after both fills end, so no two of them
// hold a connection of the pool at once, and the pool needs no connection more for it.
//
// A failed walk is logged and the next look tries again from the cursors its committed batches
// left; ctx ending is no failure. It stops for good where the search items fill's record is gone
// (store.ErrSearchItemsFillGone), which that fill's own loop has logged: search refuses for as long
// as it is gone, and waiting does not bring it back.
func RunSearchWordCountsFill(ctx context.Context, database *store.Store, leases duty.Leases) {
	runSearchWordCountsFillOn(ctx, clock.Real(), database, leases)
}

// runSearchWordCountsFillOn is RunSearchWordCountsFill with its wait between looks on c, so a test
// moves a fake to the next look.
func runSearchWordCountsFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases) {
	// Whether the next look that finds the list empty writes searchWordCountsListEmptyLine.
	sayEmpty := true
	for {
		owed, empty, stop := searchWordCountsOwed(ctx, database)
		if stop {
			return
		}
		if empty && sayEmpty {
			sayEmpty = !saySearchWordCountsListEmpty(ctx, database)
		}
		if owed {
			sayEmpty = true
			duty.Exclusive(ctx, nil, leases, searchWordCountsFillLease, time.Time{}, 0, func(ctx context.Context) {
				rows, err := database.FillSearchWordCounts(ctx)
				if err != nil && ctx.Err() == nil {
					slog.Error("dispatch: the search word counts walk failed", "error", err, "rows", rows)
				}
			})
		}
		if c.Sleep(ctx, duty.Jittered(searchWordCountsFillInterval)) != nil {
			return
		}
	}
}

// searchWordCountsOwed answers, once the search items fill reads done, whether a walk is owed, a
// project on the list, or the list is empty, and whether the loop stops: ctx ended, or the search
// items fill's record is gone. Until the fill reads done, and where a read fails otherwise, which it
// logs, it answers neither until the next look.
func searchWordCountsOwed(ctx context.Context, database *store.Store) (owed, empty, stop bool) {
	done, err := store.SearchItemsFillDone(ctx, database.Pool)
	switch {
	case ctx.Err() != nil, errors.Is(err, store.ErrSearchItemsFillGone):
		return false, false, true
	case err != nil:
		slog.Error("dispatch: the search word counts walk could not read whether the search items fill is finished", "error", err)
		return false, false, false
	case !done:
		return false, false, false
	}
	listed, err := database.SearchWordCountsListed(ctx)
	switch {
	case ctx.Err() != nil:
		return false, false, true
	case err != nil:
		slog.Error("dispatch: the search word counts walk could not read whether a project is listed", "error", err)
		return false, false, false
	}
	return listed, !listed, false
}

// saySearchWordCountsListEmpty writes searchWordCountsListEmptyLine with the relists it reads, and
// answers whether it wrote it: a read that fails is logged, and the next look that finds the list
// empty tries again.
func saySearchWordCountsListEmpty(ctx context.Context, database *store.Store) bool {
	relists, err := database.SearchWordCountsRelists(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch: the search word counts walk could not read how many times a statement relisted a project", "error", err)
		}
		return false
	}
	slog.Info(searchWordCountsListEmptyLine, "relists", relists)
	return true
}
