package api

import (
	"cmp"
	"context"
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
// then on each signal of wake, at most once each searchItemsWorkerGap, and drains again at once
// while a batch comes back full, until ctx ends. Its wake is the listener hub's on
// events.LogChannel, which a statement that queued a row notifies at its commit (migration
// 20261222175301_search_items_queue_notify), as every commit that appends an event does, which the
// hub signals after each LISTEN too (pglisten.Hub.Wake), and which events.LogWaker signals with no
// notification, for as long as the queue holds a row. So the worker also wakes on events that
// queued nothing: each pass first reads the queue's newest row (store.NewestQueuedSearchItem),
// which takes no lock, and drains only where there is one. Between passes it sends no statement.
// Every process whose roles include worker starts it (cmd/dispatch/roles.go).
//
// It takes no lease. Each batch takes, first in its own transaction, the one advisory lock every
// writer of search_items and of its BM25 counts takes (store's lockSearchItemsQuery), so two
// processes' workers and the counts fill write one batch at a time, and each batch reads the live
// tables only once it holds the lock.
//
// A read or a batch that fails is logged and the queue rows stay, since they go only with a
// batch's commit, and the worker tries again after searchItemsWorkerRetry, doubling up to
// searchItemsWorkerRetryMax. The rows that stay keep waking it meanwhile, so before that time it
// drains only where the queue's newest row is another one; ctx ending is how the loop stops and is
// no failure.
func RunSearchItemsWorker(ctx context.Context, database *store.Store, wake <-chan struct{}) {
	duty.RunWoken(ctx, searchItemsWorker(database, wake, clock.Real()))
}

func searchItemsWorker(database *store.Store, wake <-chan struct{}, c clock.Clock) duty.WokenLoop {
	retry := duty.Backoff{First: searchItemsWorkerRetry, Max: searchItemsWorkerRetryMax}
	var failed int64
	var retryAt time.Time
	return duty.WokenLoop{Wake: wake, MinGap: searchItemsWorkerGap, Clock: c, Pass: func(ctx context.Context) time.Time {
		newest, err := database.NewestQueuedSearchItem(ctx)
		if c.Now().Before(retryAt) && (err != nil || newest == failed) {
			return retryAt
		}
		if err != nil && ctx.Err() == nil {
			slog.Error("dispatch: the search items worker could not read its queue; it reads again at its retry", "error", err)
		}
		if err == nil && (newest == 0 || drainSearchItemsQueue(ctx, database)) || ctx.Err() != nil {
			retry.Reset()
			failed, retryAt = 0, time.Time{}
			return time.Time{}
		}
		failed, retryAt = newest, c.Now().Add(retry.Next())
		return retryAt
	}}
}

func drainSearchItemsQueue(ctx context.Context, database *store.Store) bool {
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

// The build before this one runs this fill under the same name, so the two builds of a roll take
// one lease.
const bm25CountsFillLease = "search-items-fill"

const bm25CountsFillRetry = 5 * time.Minute

var bm25CountsFillPauseLines = sessionanswers.PauseLines{
	Paused:    "dispatch: BM25 count fill paused for slow answers reads",
	Continues: "dispatch: BM25 count fill continues",
}

// RunBM25CountsFill makes the BM25 counts fill's pass (store.FillBM25CountsWhen) under
// bm25CountsFillLease, pausing before each batch while the answers reads latency times are slow
// (sessionanswers.Pause), and keeps trying for that lease until the fill's record reads done,
// whichever process finishes it (runLeasedFill). It tries again every retry (bm25CountsFillRetry when
// retry is zero), jittered; only a test gives one (the server's DISPATCH_TEST_LEASE_INTERVAL). Every
// process whose roles include api starts it in the background (cmd/dispatch/roles.go).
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

func runBM25CountsFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, latency *sessionanswers.Latency, retry time.Duration) {
	var pause func(context.Context) error
	if latency != nil {
		pause = sessionanswers.Pause(latency, c.Now, c.Sleep, slog.Default(), bm25CountsFillPauseLines)
	}
	loop := fillLoop{
		fill:           func(ctx context.Context) (int64, error) { return database.FillBM25CountsWhen(ctx, pause) },
		done:           database.BM25CountsFillDone,
		retry:          cmp.Or(retry, bm25CountsFillRetry),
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
	runLeasedFill(ctx, c, leases, bm25CountsFillLease, loop)
}

const searchWordCountsFillLease = "search-word-counts-fill"

const searchWordCountsFillInterval = time.Minute

const searchWordCountsListEmptyLine = "dispatch: no project is on the search word counts' list, so the triggers keep every project's counts"

// RunSearchWordCountsFill walks search_items for the search word counts
// (store.FillSearchWordCounts) whenever a project is on their list, under
// searchWordCountsFillLease, so one process of a roll walks, and looks again every
// interval (searchWordCountsFillInterval when interval is zero), jittered, until ctx ends: the
// migration lists every project once, and a recount by hand or a statement that finds a count wrong
// lists one while the server runs. A look takes no lease. It writes searchWordCountsListEmptyLine on the first look that finds the list
// empty, at its start and after each walk, with how many times in all a statement listed a project
// again, both from one statement (store.SearchWordCountsOwed), so the one line says that the
// triggers keep every project's counts and whether a statement has ever found one of them wrong.
//
// Every process whose roles include worker runs it, as a job with a lease caller of its own
// (cmd/dispatch/roles.go), since the BM25 counts fill runs in the processes whose roles include api.
// The two can run at one time: both take the search items lock for one bounded batch at a time, so a
// worker batch can wait behind one batch of each.
//
// A failed walk is logged and the next look tries again from the cursors its committed batches
// left; ctx ending is no failure.
func RunSearchWordCountsFill(ctx context.Context, database *store.Store, leases duty.Leases, interval time.Duration) {
	runSearchWordCountsFillOn(ctx, clock.Real(), database, leases, interval)
}

func runSearchWordCountsFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, interval time.Duration) {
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
