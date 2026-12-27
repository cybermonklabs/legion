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
// it drains the queue 20261201082432's triggers fill (store.TryDrainSearchItemsQueue) once at start,
// then on each signal of wake, a wake on EventsChannel, at most once each searchItemsWorkerGap,
// until ctx ends. A statement that queued a row
// notifies that channel at its commit (migration 20261222175301_search_items_queue_notify), as
// every commit that appends an event does, so the worker also wakes on events that queued nothing:
// before each batch a pass reads whether the queue holds a row (store.SearchItemsQueued), which takes
// no lock, and ends where it holds none. Between passes it sends no statement. The boot registers
// wake on the process's listener hub before the hub runs (cmd/dispatch's configureWakes), and the
// hub signals it after each LISTEN too (pglisten.Hub.Wake), so rows whose notification reached no
// process while the hub had no connection are drained then. The boot starts it in every process
// (cmd/dispatch/startup_store_loops.go).
//
// A pass drains again at once while a batch comes back full, and once more after its first batch
// that took rows and was not full, where the queue holds a row by then. Rows that a person commits
// while a batch runs wake every process, but the pass they wake in another process is refused while
// this batch runs, so the one batch more writes them without a wait for this process's next pass. It
// is one and no more: each batch costs its statements however few rows it takes, and a pass that
// drained on while any batch took a row would not end under a steady stream of writes.
//
// It takes no lease of the lease pool. Each batch tries for a lease of its own transaction, and a
// pass that finds another process's batch holding it ends without waiting. No notification says that
// the other batch ended, or that its process stopped and left its rows, so the refused worker passes
// again after searchItemsWorkerRetry, until it reads the queue empty or its own batch takes the
// lease. With the lease, a batch takes the one advisory lock every writer of search_items takes
// before it reads (store's lockSearchItemsQuery), so it still waits behind a transaction that takes
// that lock without the lease: a batch of the search items fill, of the BM25 counts fill or of the
// search word counts' walk, a recount of those counts by hand, a search's own drain where no worker
// runs, and the worker of a release before the lease during a roll.
//
// A read or a batch that fails is logged and the queue rows stay, since they go only with a
// batch's commit, and the worker tries again after searchItemsWorkerRetry; ctx ending is how the
// loop stops and is no failure.
func RunSearchItemsWorker(ctx context.Context, database *store.Store, wake <-chan struct{}) {
	duty.RunWoken(ctx, searchItemsWorker(database, wake, clock.Real()))
}

type searchItemsDrain int

const (
	searchItemsDrained searchItemsDrain = iota
	searchItemsHeldElsewhere
	searchItemsDrainFailed
)

func searchItemsWorker(database *store.Store, wake <-chan struct{}, c clock.Clock) duty.WokenLoop {
	retry := duty.Backoff{First: searchItemsWorkerRetry, Max: searchItemsWorkerRetryMax}
	return duty.WokenLoop{Wake: wake, MinGap: searchItemsWorkerGap, Clock: c, Pass: func(ctx context.Context) time.Time {
		drain := drainSearchItemsQueue(ctx, database)
		if drain == searchItemsDrainFailed && ctx.Err() == nil {
			return c.Now().Add(retry.Next())
		}
		retry.Reset()
		if drain == searchItemsHeldElsewhere {
			return c.Now().Add(searchItemsWorkerRetry)
		}
		return time.Time{}
	}}
}

func drainSearchItemsQueue(ctx context.Context, database *store.Store) searchItemsDrain {
	followedUp := false
	for ctx.Err() == nil {
		queued, err := database.SearchItemsQueued(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("dispatch: the search items worker could not read its queue; it reads again at its retry", "error", err)
			}
			return searchItemsDrainFailed
		}
		if !queued {
			return searchItemsDrained
		}
		taken, held, err := database.TryDrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("dispatch: a search items worker batch failed; its queue rows wait for the worker's retry", "error", err)
			}
			return searchItemsDrainFailed
		}
		switch {
		case !held:
			return searchItemsHeldElsewhere
		case taken == store.SearchItemsQueueBatch:
		case taken > 0 && !followedUp:
			followedUp = true
		default:
			return searchItemsDrained
		}
	}
	return searchItemsDrainFailed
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
		done:           database.SearchItemsFillDone,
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

const searchWordCountsFillLease = "search-word-counts-fill"

const searchWordCountsFillInterval = time.Minute

const searchWordCountsListEmptyLine = "dispatch: no project is on the search word counts' list, so the triggers keep every project's counts"

// RunSearchWordCountsFill walks search_items for the search word counts
// (store.FillSearchWordCounts) whenever a project is on their list, under
// searchWordCountsFillLease, so one process of a roll walks, and looks again every
// searchWordCountsFillInterval, jittered, until ctx ends: the migration lists every project once, and
// a recount by hand or a statement that finds a count wrong lists one while the server runs. A look
// takes no lease. It walks only once the search items fill reads done (store.SearchItemsFillDone): until
// then a search of the present refuses, and a walk beside the fill would add its batches to the
// ones a worker batch already waits behind. It writes searchWordCountsListEmptyLine on the first
// look that finds the list empty, at its start and after each walk, with how many times in all a
// statement listed a project again, both from one statement (store.SearchWordCountsOwed), so the one
// line says that the triggers keep every project's counts and whether a statement has ever found one
// of them wrong.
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

func runSearchWordCountsFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases) {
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
		if c.Sleep(ctx, duty.Jittered(searchWordCountsFillInterval)) != nil {
			return
		}
	}
}
