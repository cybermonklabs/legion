package search

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// RunSearchItemsWorker keeps search_items up to date with the writes of the five searched kinds:
// it drains the queue 20261201082432's triggers fill (store.TryDrainSearchItemsQueue) once at start,
// then on each signal of wake, a wake on events.EventsChannel, at most once each searchItemsWorkerGap,
// until ctx ends. A statement that queued a row
// notifies that channel at its commit (migration 20261222175301_search_items_queue_notify), as
// every commit that appends an event does, so the worker also wakes on events that queued nothing:
// before each batch a pass reads whether the queue holds a row (store.SearchItemsQueued), which takes
// no lock, and ends where it holds none. Between passes it sends no statement. The boot registers
// wake on the process's listener hub before the hub runs (cmd/dispatchd's configureWakes), and the
// hub signals it after each LISTEN too (pglisten.Hub.Wake), so rows whose notification reached no
// process while the hub had no connection are drained then. Every process whose roles include
// worker starts it (cmd/dispatchd/roles.go).
//
// A pass drains again at once while a batch leaves rows behind (store.SearchItemsBatch's More): one that
// took every row it asked for, which the time of the one before decides
// (store.SearchItemsQueueBatchTarget), one that left text files, and one of several rows that a limit
// of the server ended, which goes on with fewer. It drains once more after its first batch that
// left none, where the queue holds a row by then. Rows that a person commits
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
// else is written. A wake still starts a pass searchItemsWorkerGap after the last one, whatever the wait.
// ctx ending is how the loop stops and is no failure.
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
	retry := duty.Backoff{First: core.SearchItemsWorkerRetry, Max: core.SearchItemsWorkerRetryMax}
	return duty.WokenLoop{Wake: wake, MinGap: core.SearchItemsWorkerGap, Clock: c, Pass: func(ctx context.Context) time.Time {
		drain := drainSearchItemsQueue(ctx, database)
		if drain == searchItemsDrainFailed && ctx.Err() == nil {
			return c.Now().Add(retry.Next())
		}
		if drain == searchItemsHeldElsewhere {
			return c.Now().Add(core.SearchItemsWorkerRetry)
		}
		retry.Reset()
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
		taken, more, held, err := database.TryDrainSearchItemsQueue(ctx, versions.HeadForm)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("dispatch: a search items worker batch failed; its queue rows wait for the worker's retry", "error", err)
			}
			return searchItemsDrainFailed
		}
		switch {
		case !held:
			return searchItemsHeldElsewhere
		case more:
		case taken > 0 && !followedUp:
			followedUp = true
		default:
			return searchItemsDrained
		}
	}
	return searchItemsDrainFailed
}

const SearchWordCountsFillInterval = time.Minute

const SearchWordCountsListEmptyLine = "dispatch: no project is on the search word counts' list, so the triggers keep every project's counts"
