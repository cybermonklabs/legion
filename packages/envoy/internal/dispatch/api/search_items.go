package api

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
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
// then on each signal of wake, a wake on events.EventsChannel, at most once each searchItemsWorkerGap,
// until ctx ends. A statement that queued a row notifies that channel at its commit (migration
// 20261222175301_search_items_queue_notify), as every commit that appends an event does, and
// events.LogWaker signals it with no notification for as long as the queue holds a row. So the
// worker also wakes on events that queued nothing: before each batch a pass reads the queue
// (store.SearchItemsQueued), which takes no lock, and ends where it holds no row that the pass may
// take. Between passes it sends no statement. The boot registers
// wake on the process's listener hub before the hub runs (cmd/dispatch's configureWakes), and the
// hub signals it after each LISTEN too (pglisten.Hub.Wake), so rows whose notification reached no
// process while the hub had no connection are drained then. Every process whose roles include
// worker starts it (cmd/dispatch/roles.go).
//
// A pass drains again at once while a batch leaves rows behind (store.SearchItemsBatch's More): one that
// took every row it asked for, which the time of the one before decides
// (store.SearchItemsQueueBatchTarget), one that left text files, and one of several items that a limit
// of the server ended, which goes on with fewer rows. It drains once more after its first batch that
// left none, where the queue holds a row by then. Rows that a person commits
// while a batch runs wake every worker process, but the pass they wake in another process is refused
// while this batch runs, so the one batch more writes them without a wait for this process's next
// pass. It is one and no more, but for one after each try of a listed item (below): each batch costs
// its statements however few rows it takes, and a pass that drained on while any batch took a row
// would not end under a steady stream of writes.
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
// An item that a limit of the server ends alone (store.SearchItemEndedAloneError) goes on a list of
// this process, and the pass goes on with the rows of other items. The list has one wait, and until it
// ends no batch takes a row of a listed item, one that a new write queued included. The wait starts
// again where the limit ends an item after the last one was over, whether the item was on the list or
// joins it. Each is twice as long as the one before, from searchItemsWorkerRetry up to
// searchItemsWorkerRetryMax, until the list is empty.
//
// After the wait a pass retries the list, between two full batches too. The limit ends at most one try
// in a retry: the pass tries the items one at a time, the one listed first before the others, and stops
// at the first that the limit ends again, which goes to the list's end. Each try is a batch of every
// queue row of its item and of no other item's (store.RetrySearchItem): a batch of several items that
// the limit ends is followed by one of fewer rows, which the limit can end as well. An item leaves the
// list only once its try has ended, so an item whose try another process's batch refuses is tried alone
// in the next pass too. The batch after each try writes the rows of other items that joined the queue
// meanwhile.
//
// After any other failure of a read or a batch, which is logged, the queue rows stay, since they go
// only with a batch's commit, and the worker tries again after a wait of its own that grows the same
// way until a pass succeeds. The rows that stay keep waking the worker, so a wake inside that wait
// starts a pass only where the queue is not as the worker read it before the batch that failed
// (store.SearchItemsQueue): a row joined it, or another process wrote one. A pass that another
// process's batch refused leaves both waits as they were. ctx ending is how the loop stops and is no
// failure.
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
	return duty.WokenLoop{Wake: wake, MinGap: searchItemsWorkerGap, Clock: c, Pass: newSearchItemsPasses(database, c).pass}
}

type searchItemsPasses struct {
	database *store.Store
	clock    clock.Clock

	listed      []store.SearchItemKey
	listedUntil time.Time
	listedRetry duty.Backoff

	pause      searchItemsPause
	pauseRetry duty.Backoff
}

type searchItemsPause struct {
	until  time.Time
	queue  store.SearchItemsQueue
	beside []store.SearchItemKey
}

func newSearchItemsPasses(database *store.Store, c clock.Clock) *searchItemsPasses {
	retry := duty.Backoff{First: searchItemsWorkerRetry, Max: searchItemsWorkerRetryMax}
	return &searchItemsPasses{database: database, clock: c, listedRetry: retry, pauseRetry: retry}
}

func (p *searchItemsPasses) pass(ctx context.Context) time.Time {
	if p.clock.Now().Before(p.pause.until) {
		if queue, err := p.database.SearchItemsQueued(ctx, p.pause.beside...); err != nil || queue == p.pause.queue {
			return p.pause.until
		}
	}
	switch p.drain(ctx) {
	case searchItemsHeldElsewhere:
		return p.clock.Now().Add(searchItemsWorkerRetry)
	case searchItemsDrainFailed:
		return p.pause.until
	}
	p.pause = searchItemsPause{}
	p.pauseRetry.Reset()
	return p.listedUntil
}

func (p *searchItemsPasses) drain(ctx context.Context) searchItemsDrain {
	for retry, followedUp := false, false; ctx.Err() == nil; {
		queue, err := p.database.SearchItemsQueued(ctx, p.listed...)
		if err != nil {
			return p.failed(ctx, err, queue)
		}
		var taken int
		var more bool
		held := true
		switch {
		case retry:
			held, err = p.database.RetrySearchItem(ctx, versions.HeadForm, p.listed[0])
		case queue.Rows > 0:
			taken, more, held, err = p.database.TryDrainSearchItemsQueue(ctx, versions.HeadForm, p.listed...)
		}
		var alone *store.SearchItemEndedAloneError
		ended := errors.As(err, &alone)
		if err != nil && !ended {
			return p.failed(ctx, err, queue)
		}
		if !held {
			return searchItemsHeldElsewhere
		}
		if retry {
			p.listed = p.listed[1:]
		}
		now := p.clock.Now()
		waited := !now.Before(p.listedUntil)
		switch {
		case ended:
			slog.Error("dispatch: a limit of the database server ended a search item alone; its rows wait for the retry of such items", "error", err)
			p.listed, retry = append(slices.Clip(p.listed), alone.Item), false
			if waited {
				p.listedUntil = now.Add(p.listedRetry.Next())
			}
		case retry:
			retry = false
			if len(p.listed) == 0 {
				p.listedUntil = time.Time{}
				p.listedRetry.Reset()
			}
		case waited && len(p.listed) > 0:
			retry = true
		case more:
		case taken > 0 && !followedUp:
			followedUp = true
		default:
			return searchItemsDrained
		}
	}
	return searchItemsDrainFailed
}

func (p *searchItemsPasses) failed(ctx context.Context, err error, queue store.SearchItemsQueue) searchItemsDrain {
	if ctx.Err() == nil {
		slog.Error("dispatch: the search items worker failed; the queue's rows wait for its retry", "error", err)
	}
	p.pause = searchItemsPause{until: p.clock.Now().Add(p.pauseRetry.Next()), queue: queue, beside: p.listed}
	return searchItemsDrainFailed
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
