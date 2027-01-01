package search

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"cmp"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// RunSearchItemsWorker keeps search_items up to date with the writes of the five searched kinds:
// it drains the queue 20261201082432's triggers fill (store.TryDrainSearchItemsQueue) once at start,
// then on each signal of wake, a wake on events.SearchQueueChannel, at most once each
// searchkit.SearchItemsWorkerGap, until ctx ends. events.LogWaker signals that channel after every commit
// that appends an event, and for as long as the queue holds a row. So the worker also wakes on
// events that queued nothing: before each batch a pass reads the queue (store.SearchItemsQueued),
// which takes no lock, and ends where it holds no row that the pass may take. Between passes it sends
// no statement. The boot registers wake on the process's listener hub before the hub runs
// (cmd/dispatch's configureWakes), and the hub signals it after each LISTEN too (pglisten.Hub.Wake).
// Every process whose roles include worker starts it (cmd/dispatch/roles.go).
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
// It runs one such loop for each writer of the process (store.NewSearchItemsWriters), with a list and
// waits of its own, and wake reaches all of them. Every loop but the first rests while no batch of the
// process holds the worker's lease, so a process that another one refuses asks on one connection.
//
// It takes no lease of the lease pool. Each batch tries for a lease of its own transaction, and a
// pass that finds another process's batch holding it ends without waiting. No notification says that
// the other batch ended, or that its process stopped and left its rows, so the refused worker passes
// again after searchkit.SearchItemsWorkerRetry, until it reads the queue empty or its own batch takes the
// lease. With the lease, a batch takes the one advisory lock every writer of an item's text and of the
// counts takes before it reads (store's lockSearchItemsQuery), so it still waits behind a transaction
// that takes that lock without the lease: a batch of the BM25 counts fill or of the search word
// counts' walk, a recount of the word counts by hand, a search's own drain where no worker runs, and
// the worker of a release before the lease during a roll.
//
// An item that a limit of the server ends alone (store.SearchItemEndedAloneError) goes on a list of
// this loop, which no writer of the process takes an item of, and the pass goes on with the rows of other items. The list has one wait, and until it
// ends no batch takes a row of a listed item, one that a new write queued included. The wait starts
// again where the limit ends an item after the last one was over, whether the item was on the list or
// joins it. Each is twice as long as the one before, from searchkit.SearchItemsWorkerRetry up to
// searchkit.SearchItemsWorkerRetryMax, until the list is empty.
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
// (store.SearchItemsQueue): a row joined it, or another process wrote one. After a read that failed
// before a batch, any row counts as new. A pass that another process's batch refused leaves both waits
// as they were. ctx ending is how the loop stops and is no failure.
func RunSearchItemsWorker(ctx context.Context, database *store.Store, wake <-chan struct{}) {
	writers := database.NewSearchItemsWriters()
	first := writers[0]
	var followers sync.WaitGroup
	defer followers.Wait()
	for _, writer := range writers[1:] {
		followers.Go(func() { duty.RunWoken(ctx, searchItemsWriterLoop(writer, writer.Woken(), clock.Real())) })
	}
	duty.RunWoken(ctx, searchItemsWriterLoop(first, duty.MergeWakes(ctx, wakesOfEveryWriter(ctx, first, wake), first.Woken()), clock.Real()))
}

func wakesOfEveryWriter(ctx context.Context, first *store.SearchItemsWriter, wake <-chan struct{}) <-chan struct{} {
	if first.Woken() == nil || wake == nil {
		return wake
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

type searchItemsDrain int

const (
	searchItemsDrained searchItemsDrain = iota
	searchItemsHeldElsewhere
	searchItemsDrainFailed
)

func searchItemsWorker(database *store.Store, wake <-chan struct{}, c clock.Clock) duty.WokenLoop {
	return searchItemsWriterLoop(database.NewSearchItemsWriters()[0], wake, c)
}

func searchItemsWriterLoop(writer *store.SearchItemsWriter, wake <-chan struct{}, c clock.Clock) duty.WokenLoop {
	return duty.WokenLoop{Wake: wake, MinGap: searchkit.SearchItemsWorkerGap, Clock: c, Pass: newSearchItemsPasses(writer, c).pass}
}

type searchItemsPasses struct {
	writer *store.SearchItemsWriter
	clock  clock.Clock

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

func newSearchItemsPasses(writer *store.SearchItemsWriter, c clock.Clock) *searchItemsPasses {
	retry := duty.Backoff{First: searchkit.SearchItemsWorkerRetry, Max: searchkit.SearchItemsWorkerRetryMax}
	return &searchItemsPasses{writer: writer, clock: c, listedRetry: retry, pauseRetry: retry}
}

func (p *searchItemsPasses) rests() bool { return len(p.listed) == 0 && p.writer.Rests() }

func (p *searchItemsPasses) pass(ctx context.Context) time.Time {
	if p.rests() {
		return time.Time{}
	}
	if p.clock.Now().Before(p.pause.until) {
		if queue, err := p.writer.SearchItemsQueued(ctx, p.pause.beside...); err != nil || queue == p.pause.queue {
			return p.pause.until
		}
	}
	switch p.drain(ctx) {
	case searchItemsHeldElsewhere:
		if p.rests() {
			return time.Time{}
		}
		return p.clock.Now().Add(searchkit.SearchItemsWorkerRetry)
	case searchItemsDrainFailed:
		return p.pause.until
	}
	p.pause = searchItemsPause{}
	p.pauseRetry.Reset()
	return p.listedUntil
}

func (p *searchItemsPasses) drain(ctx context.Context) searchItemsDrain {
	for retry, followedUp := false, false; ctx.Err() == nil; {
		queue, err := p.writer.SearchItemsQueued(ctx, p.listed...)
		if err != nil {
			return p.failed(ctx, err, queue)
		}
		var taken int
		var more bool
		held := true
		switch {
		case retry:
			held, err = p.writer.RetrySearchItem(ctx, versions.HeadForm, p.listed[0])
		case queue.Rows > 0:
			taken, more, held, err = p.writer.TryDrainSearchItemsQueue(ctx, versions.HeadForm, p.listed...)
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

// BM25CountsFillLease is the lease of the BM25 counts fill. The build before this one runs the fill
// under the same name, so the two builds of a roll take one lease.
const BM25CountsFillLease = "search-items-fill"

// SearchWordCountsFillLease is the lease of the search word counts' walk.
const SearchWordCountsFillLease = "search-word-counts-fill"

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
// interval, jittered, is the time between looks (search.SearchWordCountsFillInterval when it is zero); only a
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
	interval = cmp.Or(interval, SearchWordCountsFillInterval)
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
			slog.Info(SearchWordCountsListEmptyLine, "relists", relists)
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
	fill := FillLoop{
		Fill:           func(ctx context.Context) (int64, error) { return database.FillBM25CountsWhen(ctx, pauseUntilWalkOwed) },
		Done:           database.BM25CountsFillDone,
		Gone:           store.ErrBM25CountsFillGone,
		Table:          "search_items_bm25_terms_fill",
		ExpectedRetry:  errSearchWordCountsWalkOwed,
		FailedLine:     "dispatch: BM25 count fill failed",
		DoneFailedLine: "dispatch: reading BM25 count fill progress failed",
		GoneLine:       "dispatch: BM25 count fill cannot read its progress row, or a table or function it uses is missing, so it cannot resume",
	}
	gone := false
	if _, err := database.ReopenStaleBM25CountsFill(ctx); err != nil && ctx.Err() == nil {
		if gone = fill.ProgressRowGone(err); !gone {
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
			if owed, gone = fill.Owed(ctx); owed {
				_, gone = TryLeasedFill(ctx, leases, BM25CountsFillLease, fill)
			}
		}
		if c.Sleep(ctx, nextLook.Sub(c.Now())) != nil {
			return
		}
	}
}
