package api

import (
	"cmp"
	"context"
	"errors"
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
// it drains the queue 20261201082432's triggers fill (store.TryDrainSearchItemsQueue) once at start,
// then on each signal of wake, a wake on events.EventsChannel, at most once each searchItemsWorkerGap,
// until ctx ends. A statement that queued a row
// notifies that channel at its commit (migration 20261222175301_search_items_queue_notify), as
// every commit that appends an event does, so the worker also wakes on events that queued nothing:
// before each batch a pass reads whether the queue holds a row (store.SearchItemsQueued), which takes
// no lock, and ends where it holds none. Between passes it sends no statement. The boot registers
// wake on the process's listener hub before the hub runs (cmd/dispatch's configureWakes), and the
// hub signals it after each LISTEN too (pglisten.Hub.Wake), so rows whose notification reached no
// process while the hub had no connection are drained then. Every process whose roles include
// worker starts it (cmd/dispatch/roles.go).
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
	retry := duty.Backoff{First: searchItemsWorkerRetry, Max: searchItemsWorkerRetryMax}
	return duty.WokenLoop{Wake: wake, MinGap: searchItemsWorkerGap, Clock: c, Pass: func(ctx context.Context) time.Time {
		drain := drainSearchItemsQueue(ctx, database)
		if drain == searchItemsDrainFailed && ctx.Err() == nil {
			return c.Now().Add(retry.Next())
		}
		if drain == searchItemsHeldElsewhere {
			return c.Now().Add(searchItemsWorkerRetry)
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

// BM25CountsFillLease is the lease of the BM25 counts fill. The build before this one runs the fill
// under the same name, so the two builds of a roll take one lease.
const BM25CountsFillLease = "search-items-fill"

// SearchWordCountsFillLease is the lease of the search word counts' walk.
const SearchWordCountsFillLease = "search-word-counts-fill"

const searchWordCountsFillInterval = time.Minute

const searchWordCountsListEmptyLine = "dispatch: no project is on the search word counts' list, so the triggers keep every project's counts"

// RunSearchCounts walks for the search word counts and makes the BM25 counts fill's passes until ctx
// ends. Every process whose roles include worker runs it, in one job on one lease caller
// (cmd/dispatch/roles.go), so in one process only one of the two takes the search items lock at a
// time.
//
// The walk (store.FillSearchWordCounts) runs under SearchWordCountsFillLease at each look that finds a
// project on the counts' list: the migration lists every project once, and a recount by hand or a
// statement that finds a count wrong lists one while the server runs. A failed walk is logged, and the
// next look goes on from the cursors its committed batches left. The first look that finds the list
// empty, at the start and after each walk, writes searchWordCountsListEmptyLine with how many times in
// all a statement listed a project again, so that line says whether the triggers ever kept a count
// wrong.
//
// It reopens the fill once, at its start, where the stored counts carry another fingerprint. After
// each look the job reads the fill's record and, while the record reads open, tries
// BM25CountsFillLease once for a pass (store.FillBM25CountsWhen, which calls pause before each batch).
// So a fill that another process holds does not hold up the walk, and a process takes over at its next
// look a fill that a killed one left. A pass can last for days, since pause holds it while the database
// is busy, so the looks go on between its batches and during the pause: one that finds a project listed
// ends the pass, the walk runs, and the next pass goes on from the fill's cursor.
//
// It takes nothing and writes nothing until serving closes, once the process listens and the
// registry of live server processes admitted it, as the keyword fill does (textversions'
// Config.Serving). So it writes nothing in a process the registry refuses or still waits to admit.
// ctx ending before serving closes returns at once.
//
// interval, jittered, is the time between looks (searchWordCountsFillInterval when it is zero); only a
// test gives one (the server's DISPATCH_TEST_LEASE_INTERVAL).
func RunSearchCounts(ctx context.Context, database *store.Store, leases duty.Leases, pause func(context.Context) error, serving <-chan struct{}, interval time.Duration) {
	select {
	case <-ctx.Done():
		return
	case <-serving:
	}
	runSearchCountsOn(ctx, clock.Real(), database, leases, pause, interval)
}

var errSearchWordCountsWalkOwed = errors.New("a project is on the search word counts' list, and its walk goes before the BM25 count fill")

func runSearchCountsOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, pause func(context.Context) error, interval time.Duration) {
	interval = cmp.Or(interval, searchWordCountsFillInterval)
	sayEmpty := true
	walkOwed := func(ctx context.Context) bool {
		listed, relists, err := database.SearchWordCountsOwed(ctx)
		switch {
		case ctx.Err() != nil:
			return false
		case err != nil:
			slog.Error("dispatch: the search word counts walk could not read whether it is owed", "error", err)
		case listed:
			sayEmpty = true
		case sayEmpty:
			sayEmpty = false
			slog.Info(searchWordCountsListEmptyLine, "relists", relists)
		}
		return listed
	}
	var nextLook time.Time
	setNextLook := func() { nextLook = c.Now().Add(duty.Jittered(interval)) }
	pauseUntilWalkOwed := func(ctx context.Context) error {
		for {
			if !c.Now().Before(nextLook) {
				if walkOwed(ctx) {
					return errSearchWordCountsWalkOwed
				}
				setNextLook()
			}
			if pause == nil {
				return nil
			}
			untilLook, end := c.WithDeadline(ctx, nextLook)
			err := pause(untilLook)
			cut := untilLook.Err() != nil && ctx.Err() == nil
			end()
			if !cut {
				return err
			}
		}
	}
	fill := fillLoop{
		fill:           func(ctx context.Context) (int64, error) { return database.FillBM25CountsWhen(ctx, pauseUntilWalkOwed) },
		done:           database.BM25CountsFillDone,
		gone:           store.ErrBM25CountsFillGone,
		table:          "search_items_bm25_terms_fill",
		expectedRetry:  errSearchWordCountsWalkOwed,
		failedLine:     "dispatch: BM25 count fill failed",
		doneFailedLine: "dispatch: reading BM25 count fill progress failed",
		goneLine:       "dispatch: BM25 count fill cannot read its progress row, or a table or function it uses is missing, so it cannot resume",
	}
	gone := false
	if _, err := database.ReopenStaleBM25CountsFill(ctx); err != nil && ctx.Err() == nil {
		if gone = fill.progressRowGone(err); !gone {
			slog.Error("dispatch: reopening the BM25 count fill for counts of another fingerprint failed", "error", err)
		}
	}
	warned := map[string]int{}
	for {
		if walkOwed(ctx) {
			duty.Exclusive(ctx, nil, leases, SearchWordCountsFillLease, time.Time{}, 0, func(ctx context.Context) {
				rows, err := database.FillSearchWordCounts(ctx, warned)
				if err != nil && ctx.Err() == nil {
					slog.Error("dispatch: the search word counts walk failed", "error", err, "rows", rows)
				}
			})
		}
		setNextLook()
		if !gone {
			var owed bool
			if owed, gone = fill.owed(ctx); owed {
				_, gone = tryLeasedFill(ctx, leases, BM25CountsFillLease, fill)
			}
		}
		if c.Sleep(ctx, nextLook.Sub(c.Now())) != nil {
			return
		}
	}
}
