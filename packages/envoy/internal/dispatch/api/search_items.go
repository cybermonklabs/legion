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
// it drains the queue 20261201082432's triggers fill (store.TryDrainSearchItemsQueue) once at start,
// then on each signal of wake, a wake on events.LogChannel, at most once each searchItemsWorkerGap,
// until ctx ends. A statement that queued a row notifies that channel at its commit (migration
// 20261222175301_search_items_queue_notify), as every commit that appends an event does, and
// events.LogWaker signals it with no notification for as long as the queue holds a row. So the
// worker also wakes on events that queued nothing: before each batch a pass reads the queue's newest
// row (store.NewestQueuedSearchItem), which takes no lock, and ends where there is none. Between
// passes it sends no statement. The boot registers
// wake on the process's listener hub before the hub runs (cmd/dispatch's configureWakes), and the
// hub signals it after each LISTEN too (pglisten.Hub.Wake), so rows whose notification reached no
// process while the hub had no connection are drained then. Every process whose roles include
// worker starts it (cmd/dispatch/roles.go).
//
// A pass drains again at once while a batch takes every row it asked for, which the time of the one
// before decides (store.SearchItemsQueueBatchTarget), or while the statement_timeout ends a batch of
// several rows, which goes on with fewer. It drains once more after its first batch that took rows
// and was not full, where the queue holds a row by then. Rows that a person commits
// while a batch runs wake every worker process, but the pass they wake in another process is refused
// while this batch runs, so the one batch more writes them without a wait for this process's next
// pass. It is one and no more: each batch costs its statements however few rows it takes, and a pass
// that drained on while any batch took a row would not end under a steady stream of writes.
//
// It takes no lease of the lease pool. Each batch tries for a lease of its own transaction, and a
// pass that finds another process's batch holding it ends without waiting. No notification says that
// the other batch ended, or that its process stopped and left its rows, so the refused worker passes
// again after searchItemsWorkerRetry, until it reads the queue empty or its own batch takes the
// lease. With the lease, a batch takes the one advisory lock every writer of search_items and of its
// counts takes before it reads (store's lockSearchItemsQuery), so it still waits behind a transaction
// that takes that lock without the lease: a batch of the BM25 counts fill or of the search word
// counts' walk, a recount of the word counts by hand, a search's own drain where no worker runs, and
// the worker of a release before the lease during a roll.
//
// A read or a batch that fails is logged and the queue rows stay, since they go only with a
// batch's commit, and the worker tries again after a wait that starts at searchItemsWorkerRetry and
// doubles with each failure up to searchItemsWorkerRetryMax. A pass refused between two failures leaves
// that wait as it was, so the wait keeps growing while two workers fail on the same row and nothing
// else is written. The rows that stay keep waking the worker, so a wake inside that wait starts a pass
// only where the queue holds other work (store.SearchItemsQueuedBeside): after a row that failed alone,
// any row of an item that has not failed alone since the last pass that succeeded, those queued before
// the failure included, and after any other failure, such a row queued since. A row that another
// process moved to the queue's end is therefore no new work, and neither is a new write of an item that
// failed alone, which waits for the retry. ctx ending is how the loop stops and is no failure.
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
	var pause searchItemsPause
	return duty.WokenLoop{Wake: wake, MinGap: searchItemsWorkerGap, Clock: c, Pass: func(ctx context.Context) time.Time {
		if c.Now().Before(pause.until) {
			if work, err := database.SearchItemsQueuedBeside(ctx, pause.after, pause.kinds, pause.ids); err != nil || !work {
				return pause.until
			}
		}
		drain, newest, err := drainSearchItemsQueue(ctx, database)
		if drain == searchItemsDrainFailed && ctx.Err() == nil {
			pause.failed(c.Now().Add(retry.Next()), newest, err)
			return pause.until
		}
		if drain == searchItemsHeldElsewhere {
			return c.Now().Add(searchItemsWorkerRetry)
		}
		retry.Reset()
		pause = searchItemsPause{}
		return time.Time{}
	}}
}

type searchItemsPause struct {
	until      time.Time
	after      int64
	kinds, ids []string
}

func (p *searchItemsPause) failed(until time.Time, newest int64, err error) {
	p.until, p.after = until, newest
	var alone *store.SearchItemEndedAloneError
	if !errors.As(err, &alone) {
		return
	}
	p.after = 0
	for i, id := range p.ids {
		if id == alone.ID && p.kinds[i] == alone.Kind {
			return
		}
	}
	p.kinds, p.ids = append(p.kinds, alone.Kind), append(p.ids, alone.ID)
}

func drainSearchItemsQueue(ctx context.Context, database *store.Store) (drain searchItemsDrain, newest int64, err error) {
	followedUp := false
	for ctx.Err() == nil {
		newest, err = database.NewestQueuedSearchItem(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("dispatch: the search items worker could not read its queue; it reads again at its retry", "error", err)
			}
			return searchItemsDrainFailed, 0, err
		}
		if newest == 0 {
			return searchItemsDrained, 0, nil
		}
		taken, more, held, err := database.TryDrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("dispatch: a search items worker batch failed; its queue rows wait for the worker's retry", "error", err)
			}
			return searchItemsDrainFailed, newest, err
		}
		switch {
		case !held:
			return searchItemsHeldElsewhere, newest, nil
		case more:
		case taken > 0 && !followedUp:
			followedUp = true
		default:
			return searchItemsDrained, newest, nil
		}
	}
	return searchItemsDrainFailed, newest, ctx.Err()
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
