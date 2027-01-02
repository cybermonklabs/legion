package api

import (
	"cmp"
	"context"
	"log/slog"
	"sync"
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
//
// Beside that loop a second one adds the changes of the word counts, which each batch leaves as open
// rows of search_word_changes, to the totals (store.TryApplySearchWordChanges). No batch waits for it.
//
// Where the process has several writers (store.NewSearchItemsWriters), each has a loop of its own like
// the one above, and wake reaches all of them. Every loop but the first rests while no batch of the
// process holds the worker's lease, so a process that another one refuses asks on one connection. An
// item that a limit of the server ends alone then holds up no loop: it waits by itself
// (store.SearchItemsWriter.TryDrainSearchItemsQueue), and each loop passes again when its wait is over.
func RunSearchItemsWorker(ctx context.Context, database *store.Store, wake <-chan struct{}) {
	var changes sync.WaitGroup
	changes.Go(func() { runSearchWordChangesOn(ctx, clock.Real(), database) })
	defer changes.Wait()
	writers := database.NewSearchItemsWriters(duty.Backoff{First: searchItemsWorkerRetry, Max: searchItemsWorkerRetryMax})
	if len(writers) == 0 {
		duty.RunWoken(ctx, searchItemsWorker(database, wake, clock.Real()))
		return
	}
	var others sync.WaitGroup
	defer others.Wait()
	for _, writer := range writers[1:] {
		others.Go(func() { duty.RunWoken(ctx, searchItemsWriterLoop(writer, writer.Woken(), clock.Real())) })
	}
	first := writers[0]
	duty.RunWoken(ctx, searchItemsWriterLoop(first, duty.MergeWakes(ctx, wakeEveryWriter(ctx, first, wake), first.Woken()), clock.Real()))
}

func wakeEveryWriter(ctx context.Context, first *store.SearchItemsWriter, wake <-chan struct{}) <-chan struct{} {
	if wake == nil {
		return nil
	}
	handed := make(chan struct{}, 1)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				first.Wake()
				select {
				case handed <- struct{}{}:
				default:
				}
			}
		}
	}()
	return handed
}

func searchItemsWriterLoop(writer *store.SearchItemsWriter, wake <-chan struct{}, c clock.Clock) duty.WokenLoop {
	loop := searchItemsWorker(writer, wake, c)
	pass := loop.Pass
	loop.Pass = func(ctx context.Context) time.Time {
		if writer.Rests() {
			return time.Time{}
		}
		next, retry := pass(ctx), writer.RetryAt()
		switch {
		case writer.Rests():
			return time.Time{}
		case next.IsZero() || !retry.IsZero() && retry.Before(next):
			return retry
		}
		return next
	}
	return loop
}

// searchWordChangesRest is how many times as long as a pass took the loop rests after it. A pass gets
// slower while a transaction holds an old snapshot, because it writes the frequent words' totals, whose
// old versions then stay. The rest keeps the passes of a process below a tenth of one processor.
const searchWordChangesRest = 10

func runSearchWordChangesOn(ctx context.Context, c clock.Clock, database *store.Store) {
	retry := duty.Backoff{First: searchItemsWorkerRetry, Max: searchItemsWorkerRetryMax}
	for ctx.Err() == nil {
		began := c.Now()
		added, wait, err := database.TryApplySearchWordChanges(ctx, store.SearchWordChangesEvery)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			slog.Error("dispatch: the search items worker could not add the search word changes to the totals; it tries again at its retry", "error", err)
			wait = retry.Next()
		default:
			retry.Reset()
			if added > 0 {
				wait = max(wait, searchWordChangesRest*c.Now().Sub(began))
			}
		}
		if c.Sleep(ctx, wait) != nil {
			return
		}
	}
}

type searchItemsDrain int

const (
	searchItemsDrained searchItemsDrain = iota
	searchItemsHeldElsewhere
	searchItemsDrainFailed
)

type searchItemsDrainer interface {
	SearchItemsQueued(ctx context.Context) (bool, error)
	TryDrainSearchItemsQueue(ctx context.Context, form versions.Form) (taken int, more, held bool, err error)
}

func searchItemsWorker(database searchItemsDrainer, wake <-chan struct{}, c clock.Clock) duty.WokenLoop {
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

func drainSearchItemsQueue(ctx context.Context, database searchItemsDrainer) searchItemsDrain {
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

// RunSearchCounts makes the BM25 counts fill's pass and then walks for the search word counts until
// ctx ends. Every process whose roles include worker runs it, in one job on one lease caller
// (cmd/dispatch/roles.go), so in one process only one of the two takes the search items lock at a
// time.
//
// It reopens the fill once, at its start, where the stored counts carry another fingerprint. Each
// look of the walk then reads the fill's record and, while the record reads open, tries
// BM25CountsFillLease once for a pass (store.FillBM25CountsWhen, which calls pause before each batch).
// So a fill that another process holds does not hold up the walk, and a process takes over at its next
// look a fill that a killed one left.
//
// The walk (store.FillSearchWordCounts) runs under SearchWordCountsFillLease at each look that finds a
// project on the counts' list: the migration lists every project once, and a recount by hand or a
// pass that finds a count wrong lists one while the server runs. A failed walk is logged, and the
// next look goes on from the cursors its committed batches left. The first look that finds the list
// empty, at the start and after each walk, writes searchWordCountsListEmptyLine with how many times in
// all a pass listed a project again, so that line says whether the triggers ever kept a count
// wrong.
//
// It takes nothing and writes nothing until serving closes, once the process listens and the
// registry of live server processes admitted it, as the keyword fill does (textversions'
// Config.Serving). So it writes nothing in a process the registry refuses or still waits to admit.
// ctx ending before serving closes returns at once.
//
// interval, jittered, is the wait between looks (searchWordCountsFillInterval when it is zero); only a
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
	fill := fillLoop{
		fill:           func(ctx context.Context) (int64, error) { return database.FillBM25CountsWhen(ctx, pause) },
		done:           database.BM25CountsFillDone,
		gone:           store.ErrBM25CountsFillGone,
		table:          "search_items_bm25_terms_fill",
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
	interval = cmp.Or(interval, searchWordCountsFillInterval)
	sayEmpty := true
	warned := map[string]int{}
	for {
		if !gone {
			var owed bool
			if owed, gone = fill.owed(ctx); owed {
				_, gone = tryLeasedFill(ctx, leases, BM25CountsFillLease, fill)
			}
		}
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
	}
}
