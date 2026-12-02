package api

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// searchItemsIndexHoldOptions are the search table's worker's hold's TTL, renewal and margin: the
// keyword fill's own (textversions' holdOptions), the delivery intakes'. The hold lasts 15 s on the
// database's clock after each renewal, is renewed every 5 s, and reports itself lost 2 s before it
// lapses, so the holder stops writing before any standby can take it. The renewal is also the
// bound on the holder's own statements of the hold: the take and the release.
var searchItemsIndexHoldOptions = duty.HoldOptions{TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second}

const (
	// searchItemsIndexStandbyRetry is how often a process that does not hold the worker's hold
	// tries for it with no wake: a holder that dies releases nothing, so its hold is taken within
	// the TTL and one retry, 25 s, of its last renewal, and a release the standby's listener
	// missed within one retry.
	searchItemsIndexStandbyRetry = 10 * time.Second
	// searchItemsIndexTick is how often the holder looks for a `keyword` mark or a queue row
	// (store.SearchItemsOwed), neither of which notifies: a write that appends no event, and the
	// release before's trigger, are found within one tick. A tick that finds neither runs no pass.
	searchItemsIndexTick = 250 * time.Millisecond
	// searchItemsIndexRereadFirst and searchItemsIndexRereadMax pace the holder's reads of the
	// horizon while it stands below an id a read of it saw (events.Horizon.HeldBack): 1 s,
	// doubling to 8 s, as the keyword fill's are paced.
	searchItemsIndexRereadFirst = time.Second
	searchItemsIndexRereadMax   = 8 * time.Second
	// searchItemsIndexFailRetryMax bounds the wait after a pass that failed: 1 s after the first
	// failure, doubling to a minute, so a failure that stays logs its error each minute.
	searchItemsIndexFailRetryMax = time.Minute
)

// The lines the worker's hold logs.
const (
	searchItemsIndexTookHoldLine     = "dispatch: the search table's worker took its hold; this process keeps search_items"
	searchItemsIndexStandingByLine   = "dispatch: another process holds the search table's worker's hold; standing by"
	searchItemsIndexLostHoldLine     = "dispatch: the search table's worker's hold is lost; it writes nothing more and stands by"
	searchItemsIndexReleasedHoldLine = "dispatch: the search table's worker released its hold"
)

// SearchItemsIndexConfig is what a serving process runs the search table's worker with
// (RunSearchItemsIndex).
type SearchItemsIndexConfig struct {
	// Store is the store the worker keeps. Its hold, the hold's renewal, its batches, the rebuilds
	// of a project's statistics, the fill after a reset of the event log and the related terms
	// refresh's step all run on its shared pool (RunSearchItemsIndex says why).
	Store *store.Store
	// Horizon is the process's one event horizon, which every pass reads the log up to.
	Horizon *events.Horizon
	// Serving is closed once this process serves: it listens and the registry of live server
	// processes admitted it (cmd/dispatch). The worker takes nothing and writes nothing before.
	Serving <-chan struct{}
	// Events is signalled after each commit that wrote an event (the listener hub's wake on
	// EventsChannel): the holder's passes run on it.
	Events <-chan struct{}
	// Released is signalled after a hold is released (the listener hub's wake on
	// duty.HoldReleasedChannel): a standby tries for the hold on it, as well as every
	// searchItemsIndexStandbyRetry.
	Released <-chan struct{}
	// Logger is where the worker logs; nil is slog.Default.
	Logger *slog.Logger
	// SearchStamps logs store.SearchStampTakenLine for each item each batch took, once the batch
	// committed (store.SearchItemsIndex.Stamps): DISPATCH_SEARCH_STAMPS=on.
	SearchStamps bool

	// clock is what the worker's timers run on: the standby's retry, the bounds of its take and
	// release of the hold, the hold's renewals and loss deadline (duty.HoldOptions.Clock), its
	// tick, its re-reads of the horizon and its waits after a failed pass. Nil, as every serving
	// process leaves it, is the wall clock; a test sets a clocktest.Fake, so each wait it asserts
	// comes at the moment it moves the fake to.
	clock clock.Clock
	// skipTermQueue, set by a test alone, leaves the related terms refresh's queue to the refresh
	// alone: the control of TestTheHeadKeepsBothQueuesAtMostOneBatch, which shows the queue grows
	// past one batch without the worker's step.
	skipTermQueue bool
	// waiting, when set, is called on the worker's goroutine each time the holder begins to wait
	// for its next pass (await), so after the pass before and the related terms step it ran. Nil,
	// as every serving process leaves it, calls nothing; a test reads the worker's state through
	// it.
	waiting func()
}

// RunSearchItemsIndex keeps search_items and its term statistics from the event log in a serving
// process until ctx ends, under the hold store.SearchItemsIndexHold, so one process of all those
// serving the database writes them at a time. It waits for cfg.Serving first, and takes nothing
// and writes nothing before.
//
// A process that does not hold the hold stands by: it tries for it at once, each time
// cfg.Released is signalled and every searchItemsIndexStandbyRetry, so it takes a free hold at
// once, a released hold on its notice and a dead holder's within 25 s. The holder runs a pass at
// once (store.SearchItemsIndex.Pass), and then each time cfg.Events is signalled, and at each
// tick of searchItemsIndexTick that finds a `keyword` mark or a queue row; while the horizon
// stands below an id a read of it saw, it reads it again 1 s and then up to 8 s later. It reads
// the log only up to the horizon's safe H, and does not pause on the database's load. Each batch
// checks in its own transaction that the hold is still this holder's, and once the hold is lost
// the worker writes nothing more and stands by again. A pass that fails is tried again 1 s later,
// doubling to a minute, with its error logged each time.
//
// After a pass whose batches found search_term_queue holding rows, the holder runs the related
// terms refresh's step for the projects those rows name (refreshQueuedSearchTermStats): this
// build keeps the release before's search_term_stats written as that release reads it, and the
// queue the release before's triggers fill at most one batch long.
//
// The worker reserves no connection of the lease pool, so it costs a serving process no
// connection more (store.LeasePoolSize, store.ConnectionsPerProcess). Its
// hold's statements, the hold's renewal and its batches run on the shared pool, as the release
// before's worker's batches ran there (store.DrainSearchItemsQueue). A renewal that waits there
// behind requests until the hold's loss deadline passes loses the hold, and the worker stands by
// and takes it again; it never lets two holders write, since each batch checks in its own
// transaction, under the cursor row's lock, that duty_holds still names this holder live. The
// related terms step takes no lease either, so it holds no connection beside the ones it writes
// through: each project's refresh (refreshSearchTermStats) claims and locks the project's totals
// row first, which serialises it against the refresh's own leased pass, the release before's,
// and a related-item check's (ensureSearchTermStats), each of which takes the same row lock.
//
// When ctx ends the batch in flight commits or rolls back, and the holder releases its hold, so a
// standby takes it at once, before RunSearchItemsIndex returns. It answers an error only for a
// config it cannot run with, at once and with nothing done.
func RunSearchItemsIndex(ctx context.Context, cfg SearchItemsIndexConfig) error {
	r, err := newSearchItemsIndexRunner(cfg)
	if err != nil {
		return err
	}
	r.run(ctx)
	return nil
}

// searchItemsIndexRunner is one process's worker under the hold: its config, the index its passes
// run, the clock its timers run on and the logger it logs to.
type searchItemsIndexRunner struct {
	cfg    SearchItemsIndexConfig
	index  *store.SearchItemsIndex
	clock  clock.Clock
	logger *slog.Logger
}

func newSearchItemsIndexRunner(cfg SearchItemsIndexConfig) (*searchItemsIndexRunner, error) {
	switch {
	case cfg.Store == nil:
		return nil, errors.New("search table worker: no store to keep")
	case cfg.Horizon == nil:
		return nil, errors.New("search table worker: no event horizon to read the log up to")
	case cfg.Serving == nil:
		return nil, errors.New("search table worker: no channel that says the process serves")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	c := cfg.clock
	if c == nil {
		c = clock.Real()
	}
	return &searchItemsIndexRunner{
		cfg:    cfg,
		clock:  c,
		logger: logger,
		index: &store.SearchItemsIndex{
			Store:  cfg.Store,
			Holder: uuid.New(),
			Logger: logger,
			Stamps: cfg.SearchStamps,
		},
	}, nil
}

// run waits for the process to serve, then stands by and keeps the table under the hold in turn
// until ctx ends.
func (r *searchItemsIndexRunner) run(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-r.cfg.Serving:
	}
	for {
		hold := r.standBy(ctx)
		if hold == nil {
			return
		}
		r.logger.Info(searchItemsIndexTookHoldLine, "holder", r.index.Holder)
		r.indexUnder(ctx, hold)
		if ctx.Err() != nil {
			r.release(hold)
			return
		}
		r.logger.Warn(searchItemsIndexLostHoldLine, "holder", r.index.Holder)
		// The renewal stops, and a row that still names this holder, lapsed or not, is freed,
		// which is the state the next try for the hold reads.
		r.end(hold)
	}
}

// standBy tries for the hold until it takes it, and answers it, or until ctx ends, and answers
// nil: at once, then each time cfg.Released is signalled and at each tick of a ticker of
// searchItemsIndexStandbyRetry. It says it stands by once, at the first refusal.
func (r *searchItemsIndexRunner) standBy(ctx context.Context) *duty.Hold {
	ticker := clock.NewTicker(r.clock, searchItemsIndexStandbyRetry, false)
	defer ticker.Stop()
	said, ticked := false, false
	for {
		hold, err := r.tryHold(ctx)
		switch {
		case hold != nil:
			return hold
		case err != nil:
			if ctx.Err() == nil {
				r.logger.Error("dispatch: the search table's worker could not try for its hold", "holder", r.index.Holder, "error", err)
			}
		case !said:
			r.logger.Info(searchItemsIndexStandingByLine, "holder", r.index.Holder)
			said = true
		}
		if ticked {
			ticker.Next()
			ticked = false
		}
		select {
		case <-ctx.Done():
			return nil
		case <-r.cfg.Released:
		case <-ticker.C():
			ticker.Took()
			ticked = true
		}
	}
}

// tryHold takes the hold when no other holder holds it live, within one renewal interval. The
// hold runs on the worker's clock too: its renewals and its loss deadline.
func (r *searchItemsIndexRunner) tryHold(ctx context.Context) (*duty.Hold, error) {
	bounded, cancel := r.clock.WithTimeout(ctx, searchItemsIndexHoldOptions.Renew)
	defer cancel()
	opts := searchItemsIndexHoldOptions
	opts.Clock = r.clock
	opts.Logger = r.logger
	return duty.TryHold(bounded, r.cfg.Store.Pool, store.SearchItemsIndexHold, r.index.Holder, opts)
}

// indexUnder runs the worker's passes under hold until ctx ends or the hold is lost: a pass at
// once, then one at each wake (await). Everything runs on a context the hold's loss ends, so a
// batch in flight as the hold is lost rolls back.
func (r *searchItemsIndexRunner) indexUnder(ctx context.Context, hold *duty.Hold) {
	held, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		select {
		case <-hold.Lost():
			stop()
		case <-held.Done():
		}
	}()
	// A wake that came while this process stood by is answered by the pass that starts now.
	select {
	case <-r.cfg.Events:
	default:
	}
	reread, failWait := searchItemsIndexRereadFirst, searchItemsIndexRereadFirst
	for {
		pass, err := r.index.Pass(held, r.cfg.Horizon)
		if ctx.Err() != nil || r.lost(held, hold, err) {
			return
		}
		var due time.Duration
		woken := true
		if err != nil {
			r.logger.Error("dispatch: the search table's worker's pass failed; it tries again", "retry_in", failWait, "error", err)
			due, woken = failWait, false
			failWait = min(2*failWait, searchItemsIndexFailRetryMax)
		} else {
			failWait = searchItemsIndexRereadFirst
			if pass.TermQueue && !r.cfg.skipTermQueue {
				r.refreshTermQueue(held)
			}
			if r.cfg.Horizon.HeldBack(pass.Safe) {
				due = reread
				reread = min(2*reread, searchItemsIndexRereadMax)
			} else {
				reread = searchItemsIndexRereadFirst
			}
		}
		if !r.await(held, due, woken) {
			return
		}
	}
}

// lost is whether the pass that answered err ended because the hold is no longer this holder's:
// its loss closed held, a batch found duty_holds naming another holder or none
// (duty.ErrHoldLost), or the hold's loss deadline passed while the pass ran.
func (r *searchItemsIndexRunner) lost(held context.Context, hold *duty.Hold, err error) bool {
	return held.Err() != nil || errors.Is(err, duty.ErrHoldLost) ||
		(err != nil && !r.clock.Now().Before(hold.Deadline()))
}

// await waits for the next pass and answers false once held ends instead: due later when due is
// not zero; at cfg.Events and at a tick that finds a `keyword` mark or a queue row
// (store.SearchItemsOwed) when woken. A tick that finds neither waits on.
func (r *searchItemsIndexRunner) await(held context.Context, due time.Duration, woken bool) bool {
	if r.cfg.waiting != nil {
		r.cfg.waiting()
	}
	var timer <-chan time.Time
	if due > 0 {
		t := r.clock.NewTimer(due)
		defer t.Stop()
		timer = t.C()
	}
	var wakes <-chan struct{}
	var ticker *clock.Ticker
	var ticks <-chan time.Time
	if woken {
		wakes = r.cfg.Events
		ticker = clock.NewTicker(r.clock, searchItemsIndexTick, false)
		defer ticker.Stop()
	}
	for {
		if ticker != nil {
			ticks = ticker.C()
		}
		select {
		case <-held.Done():
			return false
		case <-timer:
			return true
		case <-wakes:
			return true
		case <-ticks:
			ticker.Took()
			owed, err := r.cfg.Store.SearchItemsOwed(held)
			if err != nil && held.Err() == nil {
				r.logger.Warn("dispatch: the search table's worker could not read whether a mark or a queue row waits", "error", err)
			}
			if owed {
				return true
			}
			ticker.Next()
		}
	}
}

// refreshTermQueue runs the related terms refresh's step for the projects search_term_queue
// names (refreshQueuedSearchTermStats), with no lease: each project's refresh claims and locks
// its totals row, which serialises it against every other refresh of the project
// (RunSearchItemsIndex's comment says why it takes no lease).
func (r *searchItemsIndexRunner) refreshTermQueue(ctx context.Context) {
	refreshQueuedSearchTermStats(ctx, r.cfg.Store.Pool, r.logger)
}

// searchTermQueuedProjectsQuery is every project a row of search_term_queue names
// (searchTermQueueProjectSQL).
const searchTermQueuedProjectsQuery = `select distinct p.project_key
  from (select ` + searchTermQueueProjectSQL + ` as project_key from search_term_queue q) p
 where p.project_key is not null
 order by 1`

// refreshQueuedSearchTermStats is the related terms refresh's pass over the projects the queue
// names alone: each project's refresh in its own transaction (refreshSearchTermStats, with its own
// claim of the totals row and its own choice of a step or a full build), then the sweep of the rows
// no project can apply (sweepSearchTermQueue). A project the queue names no row of is left as it
// is, which is what the refresh's own pass would leave of it. A failure is logged, and the next
// pass that finds the rows tries again.
func refreshQueuedSearchTermStats(ctx context.Context, pool *store.Pool, logger *slog.Logger) {
	rows, err := pool.Query(ctx, searchTermQueuedProjectsQuery)
	if err != nil {
		if ctx.Err() == nil {
			logger.Warn("dispatch: list the projects the search term queue names", "error", err)
		}
		return
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		if ctx.Err() == nil {
			logger.Warn("dispatch: list the projects the search term queue names", "error", err)
		}
		return
	}
	for _, project := range projects {
		result, err := refreshSearchTermStats(ctx, pool, project)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			logger.Warn("dispatch: refresh a project's search term statistics from its queue", "project", project, "error", err)
			continue
		}
		if result.Mode == searchTermModeFull {
			logger.Info("dispatch: search term statistics refreshed for a project", "project", project, "mode", result.Mode, "changes", result.Changes)
		}
	}
	sweepSearchTermQueue(ctx, pool)
}

// release ends the holder's hold as ctx ends, freeing it at once for a standby, and says so. A
// hold already lost is ended without the line.
func (r *searchItemsIndexRunner) release(hold *duty.Hold) {
	select {
	case <-hold.Lost():
		r.end(hold)
		return
	default:
	}
	if r.end(hold) {
		r.logger.Info(searchItemsIndexReleasedHoldLine, "holder", r.index.Holder)
	}
}

// end releases hold (duty.Hold.Release): it stops the renewal and deletes the hold's row while it
// still names this holder, notifying the standbys. It runs on a context of its own, bounded by one
// renewal interval, since it must reach the database when the process's context has ended. It
// answers whether the release reached the database.
func (r *searchItemsIndexRunner) end(hold *duty.Hold) bool {
	releasing, cancel := r.clock.WithTimeout(context.Background(), searchItemsIndexHoldOptions.Renew)
	defer cancel()
	if err := hold.Release(releasing); err != nil {
		r.logger.Error("dispatch: the search table's worker could not release its hold", "holder", r.index.Holder, "error", err)
		return false
	}
	return true
}

// searchItemsFillLease names the lease the one pass of the search items fill runs under, so one
// process of a roll fills and the other skips: two would walk the same keyset, each batch of the
// second waiting on the shared lock behind the first's and writing nothing the first had not.
// Lower case and hyphenated, as every other lease name is (they are listed in
// store.LeasePoolSize's comment).
const searchItemsFillLease = "search-items-fill"

// searchItemsFillRetry is how long a process waits before trying for the lease again after a try
// that neither finished the fill nor ran at all, for the reason embeddingProjectKeyFillRetry gives:
// a holder that dies mid-pass costs the fill that wait rather than lasting until something next
// boots.
const searchItemsFillRetry = 5 * time.Minute

// RunSearchItemsFill makes store.FillSearchItems' pass under searchItemsFillLease, and keeps
// trying for that lease until the fill's record reads done, whichever process finishes it. The boot
// starts it in the background (cmd/dispatch/main.go); this is the lease around it. Each batch of
// the pass moves the term statistics by the items it writes, as the worker's batches do
// (store's fillSearchItemsBatch).
//
// Its loop is runLeasedFill's (api/leased_fill.go), for the reasons given there:
// duty.Exclusive makes one attempt, so the process that skipped tries again every
// searchItemsFillRetry, jittered; duty's loops tick for ever and gate on a period, and a pass made
// once in the life of a release has no period. A failure is logged and the process serves on,
// since keyword search still reads the live tables; ctx ending is no failure. The one failure it
// stops on for good is the fill's record not being there to read (store.ErrSearchItemsFillGone,
// progressRowGone): waiting brings neither the row nor its table back.
func RunSearchItemsFill(ctx context.Context, database *store.Store, leases duty.Leases) {
	runSearchItemsFillOn(ctx, clock.Real(), database, leases)
}

// runSearchItemsFillOn is RunSearchItemsFill with its wait between tries on c, so a test moves a
// fake to the next try.
func runSearchItemsFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases) {
	runLeasedFill(ctx, c, leases, leasedFill{
		lease:          searchItemsFillLease,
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
