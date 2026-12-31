package search

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// RunSearchItemsWorker keeps search_items up to date with the writes of the five searched kinds:
// it drains the queue 20261201082432's triggers fill (store.TryDrainSearchItemsQueue) once at start,
// then on each signal of wake, a wake on events.EventsChannel, at most once each core.SearchItemsWorkerGap,
// until ctx ends. A statement that queued a row notifies that channel at its commit (migration
// 20261222175301_search_items_queue_notify), as every commit that appends an event does, and
// events.LogWaker signals it with no notification where it finds other rows in the queue than before.
// So the worker also wakes on events that queued nothing: before each batch a pass reads the queue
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
// again after core.SearchItemsWorkerRetry, until it reads the queue empty or its own batch takes the
// lease. With the lease, a batch takes the one advisory lock every writer of an item's text and of the
// counts takes before it reads (store's lockSearchItemsQuery), so it still waits behind a transaction
// that takes that lock without the lease: a batch of the BM25 counts fill or of the search word
// counts' walk, a recount of the word counts by hand, a search's own drain where no worker runs, and
// the worker of a release before the lease during a roll.
//
// An item that a limit of the server ends alone (store.SearchItemEndedAloneError) goes on a list of
// this process, and the pass goes on with the rows of other items. The list has one wait, and until it
// ends no batch takes a row of a listed item, one that a new write queued included. The wait starts
// again where the limit ends an item after the last one was over, whether the item was on the list or
// joins it. Each is twice as long as the one before, from core.SearchItemsWorkerRetry up to
// core.SearchItemsWorkerRetryMax, until the list is empty.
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
// way until a pass succeeds. Every commit to the event log wakes the worker, so a wake inside that wait
// starts a pass only where the queue is not as the worker read it before the batch that failed
// (store.SearchItemsQueue): a row joined it, or another process wrote one. Where a read of the queue
// fails, in that wait or before a batch, the worker reads it again after core.SearchItemsWorkerRetry,
// since the wake may not come again. After one that failed before a batch, any row counts as new.
// A pass that another process's batch refused leaves both waits as they were. ctx ending is how the
// loop stops and is no failure.
func RunSearchItemsWorker(ctx context.Context, database *store.Store, wake <-chan struct{}) {
	duty.RunWoken(ctx, searchItemsWorker(database, wake, clock.Real()))
}

type searchItemsDrain int

const (
	searchItemsDrained searchItemsDrain = iota
	searchItemsHeldElsewhere
	searchItemsDrainFailed
	searchItemsUnread
)

func searchItemsWorker(database *store.Store, wake <-chan struct{}, c clock.Clock) duty.WokenLoop {
	return duty.WokenLoop{Wake: wake, MinGap: core.SearchItemsWorkerGap, Clock: c, Pass: newSearchItemsPasses(database, c).pass}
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
	retry := duty.Backoff{First: core.SearchItemsWorkerRetry, Max: core.SearchItemsWorkerRetryMax}
	return &searchItemsPasses{database: database, clock: c, listedRetry: retry, pauseRetry: retry}
}

func (p *searchItemsPasses) pass(ctx context.Context) time.Time {
	if p.clock.Now().Before(p.pause.until) {
		queue, err := p.database.SearchItemsQueued(ctx, p.pause.beside...)
		if err != nil {
			return p.nextRead()
		}
		if queue == p.pause.queue {
			return p.pause.until
		}
	}
	switch p.drain(ctx) {
	case searchItemsHeldElsewhere:
		return p.clock.Now().Add(core.SearchItemsWorkerRetry)
	case searchItemsDrainFailed:
		return p.pause.until
	case searchItemsUnread:
		return p.nextRead()
	}
	p.pause = searchItemsPause{}
	p.pauseRetry.Reset()
	return p.listedUntil
}

func (p *searchItemsPasses) nextRead() time.Time {
	if next := p.clock.Now().Add(core.SearchItemsWorkerRetry); next.Before(p.pause.until) {
		return next
	}
	return p.pause.until
}

func (p *searchItemsPasses) drain(ctx context.Context) searchItemsDrain {
	for retry, followedUp := false, false; ctx.Err() == nil; {
		queue, err := p.database.SearchItemsQueued(ctx, p.listed...)
		if err != nil {
			p.failed(ctx, err, queue)
			return searchItemsUnread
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

const SearchWordCountsFillInterval = time.Minute

const SearchWordCountsListEmptyLine = "dispatch: no project is on the search word counts' list, so the triggers keep every project's counts"
