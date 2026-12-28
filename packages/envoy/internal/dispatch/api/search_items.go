package api

import (
	"cmp"
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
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
// writer of search_items and of its BM25 counts takes (store's lockSearchItemsQuery), so two
// processes' workers and the counts fill write one batch at a time, and each batch reads the live
// tables only once it holds the lock.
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

// BM25CountsFillLease is the lease of the BM25 counts fill. The build before this one runs the fill
// under the same name, so the two builds of a roll take one lease.
const BM25CountsFillLease = "search-items-fill"

const bm25CountsFillRetry = 5 * time.Minute

// RunSearchCounts makes the BM25 counts fill's pass and then walks for the search word counts until
// ctx ends. Every process whose roles include worker runs it, in one job on one lease caller
// (cmd/dispatch/roles.go), so in one process only one of the two takes the search items lock at a
// time.
//
// The pass (store.FillBM25CountsWhen) runs under BM25CountsFillLease and calls pause before each
// batch. The process keeps trying for that lease until the fill's record reads done, whichever
// process finishes it (runLeasedFill). Each later look of the walk reads the record again and tries
// the lease once, so a process already in the walk finishes a fill that a later boot reopened and
// left when it died, and a fill that another process holds does not hold up a walk that has begun.
//
// It takes nothing and writes nothing until serving closes, once the process listens and the
// registry of live server processes admitted it, as the keyword fill does (textversions'
// Config.Serving). So it writes nothing in a process the registry refuses or still waits to admit.
// ctx ending before serving closes returns at once.
//
// interval, jittered, is both the wait for another try at a held lease (bm25CountsFillRetry when it
// is zero) and the walk's wait between looks (searchWordCountsFillInterval when it is zero); only a
// test gives one (the server's DISPATCH_TEST_LEASE_INTERVAL).
func RunSearchCounts(ctx context.Context, database *store.Store, leases duty.Leases, pause func(context.Context) error, serving <-chan struct{}, interval time.Duration) {
	select {
	case <-ctx.Done():
		return
	case <-serving:
	}
	runSearchCountsOn(ctx, clock.Real(), database, leases, pause, interval)
}

func runSearchCountsOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, pause func(context.Context) error, interval time.Duration) {
	gone := runBM25CountsFillOn(ctx, c, database, leases, pause, interval)
	fill := bm25CountsFill(database, pause, interval)
	runSearchWordCountsFillOn(ctx, c, database, leases, interval, func(ctx context.Context) {
		if gone {
			return
		}
		var owed bool
		if owed, gone = fill.owed(ctx); owed {
			_, gone = tryLeasedFill(ctx, leases, BM25CountsFillLease, fill)
		}
	})
}

func bm25CountsFill(database *store.Store, pause func(context.Context) error, retry time.Duration) fillLoop {
	return fillLoop{
		fill:           func(ctx context.Context) (int64, error) { return database.FillBM25CountsWhen(ctx, pause) },
		done:           database.BM25CountsFillDone,
		retry:          cmp.Or(retry, bm25CountsFillRetry),
		gone:           store.ErrBM25CountsFillGone,
		table:          "search_items_bm25_terms_fill",
		failedLine:     "dispatch: BM25 count fill failed",
		doneFailedLine: "dispatch: reading BM25 count fill progress failed",
		goneLine:       "dispatch: BM25 count fill cannot read its progress row, or a table or function it uses is missing, so it cannot resume",
	}
}

func runBM25CountsFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, pause func(context.Context) error, retry time.Duration) (gone bool) {
	fill := bm25CountsFill(database, pause, retry)
	if _, err := database.ReopenStaleBM25CountsFill(ctx); err != nil {
		if ctx.Err() != nil {
			return false
		}
		if fill.progressRowGone(err) {
			return true
		}
		slog.Error("dispatch: reopening the BM25 count fill for counts of another fingerprint failed", "error", err)
	}
	owed, gone := fill.owed(ctx)
	if !owed {
		return gone
	}
	return runLeasedFill(ctx, c, leases, BM25CountsFillLease, fill)
}

// SearchWordCountsFillLease is the lease of the search word counts' walk.
const SearchWordCountsFillLease = "search-word-counts-fill"

const searchWordCountsFillInterval = time.Minute

const searchWordCountsListEmptyLine = "dispatch: no project is on the search word counts' list, so the triggers keep every project's counts"

// runSearchWordCountsFillOn walks search_items for the search word counts
// (store.FillSearchWordCounts) whenever a project is on their list, under
// SearchWordCountsFillLease, so one process of a roll walks, and looks again every
// interval (searchWordCountsFillInterval when interval is zero), jittered, until ctx ends: the
// migration lists every project once, and a recount by hand or a statement that finds a count wrong
// lists one while the server runs. A look takes no lease, and each but the first calls beforeLook.
// It writes searchWordCountsListEmptyLine on the first look that finds the list
// empty, at its start and after each walk, with how many times in all a statement listed a project
// again, both from one statement (store.SearchWordCountsOwed), so the one line says that the
// triggers keep every project's counts and whether a statement has ever found one of them wrong.
//
// A failed walk is logged and the next look tries again from the cursors its committed batches
// left; ctx ending is no failure.
func runSearchWordCountsFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, interval time.Duration, beforeLook func(context.Context)) {
	interval = cmp.Or(interval, searchWordCountsFillInterval)
	sayEmpty := true
	warned := map[string]int{}
	for {
		listed, relists, err := database.SearchWordCountsOwed(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			slog.Error("dispatch: the search word counts walk could not read whether it is owed", "error", err)
		case listed:
			sayEmpty = true
			duty.Exclusive(ctx, nil, leases, SearchWordCountsFillLease, time.Time{}, 0, func(ctx context.Context) {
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
		beforeLook(ctx)
	}
}
