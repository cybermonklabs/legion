package api

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SearchKeywordRebuildInterval is how old an index's newest rebuild may grow before the scheduled
// rebuild runs it again. A bm25 index's word statistics may count a row that left a reader's
// access or was deleted until that index is rebuilt, with no bound on how long, so the interval
// is set by what a rebuild costs. REINDEX INDEX CONCURRENTLY of every partition's index of a
// corpus of two-thirds of today's searchable items took 10.3-11.0 s for each partition of about
// 25,000 rows and 118 s for the largest, of 156,780, with the backend on the CPU for over 99% of
// each, and 1,200 s for a copy of the largest at ten times its rows. At ten times today's items
// that per-project part of a pass comes to about fifty minutes of one core, which once a day is
// under 4% of one core over the day. Those measurements predate the public keyword table: what
// rebuilding its indexes, and pruning it first, adds to a pass is not measured, so the figures
// cover the per-project part of a pass and not the whole of it.
const SearchKeywordRebuildInterval = 24 * time.Hour

// searchKeywordRebuildHoldOptions are the scheduled rebuild's hold's TTL, renewal and margin, the
// search table's worker's (searchItemsIndexHoldOptions): its statements run on the shared pool,
// and the rebuilds on the compaction pool, so no renewal waits behind a rebuild.
var searchKeywordRebuildHoldOptions = duty.HoldOptions{TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second}

const (
	// searchKeywordRebuildStandbyRetry is how often a process that does not hold the hold tries
	// for it: a rebuild is due at most once a day an index, so a minute's delay costs nothing.
	searchKeywordRebuildStandbyRetry = time.Minute
	// searchKeywordRebuildRecheck is the longest the holder waits between passes, so an index
	// that appears, a new project's partition, is seen within it.
	searchKeywordRebuildRecheck = 10 * time.Minute
	// searchKeywordRebuildRetry is how long after a failed rebuild the index is tried again, at
	// most the interval.
	searchKeywordRebuildRetry = time.Hour
)

// The lines the scheduled rebuild logs.
const (
	searchKeywordRebuildTookHoldLine  = "dispatch: the keyword indexes' scheduled rebuild took its hold"
	searchKeywordRebuildLostHoldLine  = "dispatch: the keyword indexes' scheduled rebuild lost its hold; it rebuilds nothing more and stands by"
	searchKeywordRebuildRebuiltLine   = "dispatch: keyword index rebuilt"
	searchKeywordRebuildFailedLine    = "dispatch: keyword index rebuild failed"
	searchKeywordRebuildLeftoverLine  = "dispatch: dropped an unfinished keyword index rebuild's leftover"
	searchKeywordRebuildPrunedLine    = "dispatch: pruned the public keyword table's rows of projects that are not public"
	searchKeywordRebuildPassFailsLine = "dispatch: the keyword indexes' scheduled rebuild pass failed; it tries again"
)

// SearchKeywordRebuildConfig is what a serving process runs the keyword indexes' scheduled rebuild
// with (RunSearchKeywordRebuild).
type SearchKeywordRebuildConfig struct {
	// Store is the store whose keyword indexes it keeps: the hold and the record on its shared
	// pool, the rebuilds on its compaction pool.
	Store *store.Store
	// Serving is closed once this process serves (cmd/dispatch); nothing is taken before.
	Serving <-chan struct{}
	// Logger is where it logs; nil is slog.Default.
	Logger *slog.Logger
	// Interval is SearchKeywordRebuildInterval where zero. A test shortens it.
	Interval time.Duration

	// clock is what its timers and its record's times run on; nil, as every serving process
	// leaves it, is the wall clock.
	clock clock.Clock
}

// RunSearchKeywordRebuild rebuilds each bm25 index of the keyword table's partitions and of the
// public keyword table (store.KeywordIndexes) with REINDEX INDEX CONCURRENTLY on a fixed schedule
// until ctx ends, under the hold store.SearchKeywordRebuildHold, so one process of all those
// serving the database rebuilds at a time. It waits for cfg.Serving first.
//
// Each pass first drops the invalid indexes an unfinished rebuild left (store.KeywordLeftovers),
// then brings search_keyword_rebuilds to the catalog (store.ObserveKeywordIndexes): an index seen
// for the first time is due one interval later, since it was just built. Then it rebuilds each
// index whose newest rebuild is an interval old, oldest first, one at a time, recording its start,
// end and outcome; before an index of the public keyword table it deletes that table's rows of
// every project that is not public now (store.PruneKeywordPublicRows). A failed one is due again
// searchKeywordRebuildRetry later. The holder waits until the next index is due, or
// searchKeywordRebuildRecheck at most. The schedule counts from the record, so a restart or
// another holder takes it up where it stood. Once the hold is lost the rebuild in flight is
// cancelled and the process stands by. Each table is read only where it exists: a pass finds no
// index of a table that does not exist and does nothing for it, and does nothing at all where
// neither exists. It answers an error only for a config it cannot run with.
func RunSearchKeywordRebuild(ctx context.Context, cfg SearchKeywordRebuildConfig) error {
	r, err := newSearchKeywordRebuilder(cfg)
	if err != nil {
		return err
	}
	r.run(ctx)
	return nil
}

type searchKeywordRebuilder struct {
	cfg      SearchKeywordRebuildConfig
	clock    clock.Clock
	logger   *slog.Logger
	holder   uuid.UUID
	interval time.Duration
}

func newSearchKeywordRebuilder(cfg SearchKeywordRebuildConfig) (*searchKeywordRebuilder, error) {
	switch {
	case cfg.Store == nil:
		return nil, errors.New("keyword index rebuild: no store to keep")
	case cfg.Serving == nil:
		return nil, errors.New("keyword index rebuild: no channel that says the process serves")
	case cfg.Interval < 0:
		return nil, errors.New("keyword index rebuild: a negative interval")
	}
	r := &searchKeywordRebuilder{cfg: cfg, clock: cfg.clock, logger: cfg.Logger, holder: uuid.New(), interval: cfg.Interval}
	if r.clock == nil {
		r.clock = clock.Real()
	}
	if r.logger == nil {
		r.logger = slog.Default()
	}
	if r.interval == 0 {
		r.interval = SearchKeywordRebuildInterval
	}
	return r, nil
}

func (r *searchKeywordRebuilder) run(ctx context.Context) {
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
		r.logger.Info(searchKeywordRebuildTookHoldLine, "holder", r.holder)
		r.rebuildUnder(ctx, hold)
		lost := ctx.Err() == nil
		r.release(hold)
		if !lost {
			return
		}
		r.logger.Warn(searchKeywordRebuildLostHoldLine, "holder", r.holder)
	}
}

// standBy tries for the hold at once and then every searchKeywordRebuildStandbyRetry until it
// takes it, and answers nil once ctx ends.
func (r *searchKeywordRebuilder) standBy(ctx context.Context) *duty.Hold {
	ticker := clock.NewTicker(r.clock, searchKeywordRebuildStandbyRetry, false)
	defer ticker.Stop()
	for {
		bounded, cancel := r.clock.WithTimeout(ctx, searchKeywordRebuildHoldOptions.Renew)
		opts := searchKeywordRebuildHoldOptions
		opts.Clock, opts.Logger = r.clock, r.logger
		hold, err := duty.TryHold(bounded, r.cfg.Store.Pool, store.SearchKeywordRebuildHold, r.holder, opts)
		cancel()
		if hold != nil {
			return hold
		}
		if err != nil && ctx.Err() == nil {
			r.logger.Error("dispatch: the keyword indexes' scheduled rebuild could not try for its hold", "holder", r.holder, "error", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C():
			ticker.Took()
			ticker.Next()
		}
	}
}

// rebuildUnder runs passes under hold until ctx ends or the hold is lost, on a context the loss
// ends, so a rebuild in flight is cancelled.
func (r *searchKeywordRebuilder) rebuildUnder(ctx context.Context, hold *duty.Hold) {
	held, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		select {
		case <-hold.Lost():
			stop()
		case <-held.Done():
		}
	}()
	for {
		wait, err := r.pass(held)
		if held.Err() != nil {
			return
		}
		if err != nil {
			r.logger.Error(searchKeywordRebuildPassFailsLine, "retry_in", searchKeywordRebuildRecheck, "error", err)
			wait = searchKeywordRebuildRecheck
		}
		timer := r.clock.NewTimer(min(wait, searchKeywordRebuildRecheck))
		select {
		case <-held.Done():
			timer.Stop()
			return
		case <-timer.C():
		}
	}
}

// pass drops the leftovers, brings the record to the catalog, rebuilds every index that is due,
// and answers how long until the next one is.
func (r *searchKeywordRebuilder) pass(ctx context.Context) (time.Duration, error) {
	database := r.cfg.Store.Pool
	compaction, err := database.Compaction()
	if err != nil {
		return 0, err
	}
	leftovers, err := store.KeywordLeftovers(ctx, database)
	if err != nil {
		return 0, err
	}
	for _, leftover := range leftovers {
		if err := store.DropKeywordLeftover(ctx, compaction, leftover); err != nil {
			return 0, err
		}
		r.logger.Info(searchKeywordRebuildLeftoverLine, "index", leftover)
	}
	live, err := store.KeywordIndexes(ctx, database)
	if err != nil {
		return 0, err
	}
	if err := store.ObserveKeywordIndexes(ctx, database, live, r.clock.Now()); err != nil {
		return 0, err
	}
	rebuilds, err := store.KeywordRebuilds(ctx, database)
	if err != nil {
		return 0, err
	}
	now := r.clock.Now()
	due := slices.DeleteFunc(slices.Clone(rebuilds), func(rebuild store.KeywordRebuild) bool {
		return r.dueAt(rebuild).After(now)
	})
	slices.SortStableFunc(due, func(a, b store.KeywordRebuild) int { return r.dueAt(a).Compare(r.dueAt(b)) })
	for _, rebuild := range due {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		if err := r.rebuild(ctx, compaction, rebuild); err != nil {
			return 0, err
		}
	}
	rebuilds, err = store.KeywordRebuilds(ctx, database)
	if err != nil {
		return 0, err
	}
	wait := searchKeywordRebuildRecheck
	now = r.clock.Now()
	for _, rebuild := range rebuilds {
		wait = min(wait, max(0, r.dueAt(rebuild).Sub(now)))
	}
	return wait, nil
}

// rebuild runs one index's rebuild and records it. Before an index of the public keyword table, it
// deletes that table's rows of every project that is not public now (store.PruneKeywordPublicRows),
// so that the rebuild counts none of them. Only a failure to record answers an error: a failed
// prune or rebuild is recorded as failed and logged.
func (r *searchKeywordRebuilder) rebuild(ctx context.Context, compaction *pgxpool.Pool, rebuild store.KeywordRebuild) error {
	started := r.clock.Now()
	if err := store.StartKeywordRebuild(ctx, r.cfg.Store.Pool, rebuild.Index, started); err != nil {
		return err
	}
	var failed error
	if rebuild.Table == store.SearchKeywordPublicTable {
		pruned, err := store.PruneKeywordPublicRows(ctx, r.cfg.Store.Pool)
		if err != nil {
			failed = err
		} else if pruned > 0 {
			r.logger.Info(searchKeywordRebuildPrunedLine, "table", rebuild.Table, "rows", pruned)
		}
	}
	if failed == nil {
		failed = store.RebuildKeywordIndex(ctx, compaction, rebuild.Index)
	}
	if failed != nil && ctx.Err() != nil {
		// The hold was lost or the process is ending: the next holder records the row it left
		// running as failed (store.ObserveKeywordIndexes) and drops the leftover.
		return ctx.Err()
	}
	finished := r.clock.Now()
	if err := store.EndKeywordRebuild(ctx, r.cfg.Store.Pool, rebuild.Index, finished, failed); err != nil {
		return err
	}
	if failed != nil {
		r.logger.Error(searchKeywordRebuildFailedLine, "index", rebuild.Index, "table", rebuild.Table, "error", failed)
		return nil
	}
	r.logger.Info(searchKeywordRebuildRebuiltLine, "index", rebuild.Index, "table", rebuild.Table,
		"elapsed_ms", finished.Sub(started).Milliseconds())
	return nil
}

// dueAt is when rebuild's index is next due: an interval after it was first seen or last
// rebuilt, and searchKeywordRebuildRetry (at most the interval) after a failed rebuild.
func (r *searchKeywordRebuilder) dueAt(rebuild store.KeywordRebuild) time.Time {
	switch {
	case rebuild.Outcome == store.KeywordRebuildFailed && rebuild.FinishedAt != nil:
		return rebuild.FinishedAt.Add(min(searchKeywordRebuildRetry, r.interval))
	case rebuild.Outcome == store.KeywordRebuildDone && rebuild.FinishedAt != nil:
		return rebuild.FinishedAt.Add(r.interval)
	case rebuild.Outcome == store.KeywordRebuildRunning:
		return r.clock.Now()
	}
	return rebuild.ObservedAt.Add(r.interval)
}

// release ends hold on a context of its own, bounded by one renewal interval, since it must reach
// the database when the process's context has ended.
func (r *searchKeywordRebuilder) release(hold *duty.Hold) {
	releasing, cancel := r.clock.WithTimeout(context.Background(), searchKeywordRebuildHoldOptions.Renew)
	defer cancel()
	if err := hold.Release(releasing); err != nil {
		r.logger.Error("dispatch: the keyword indexes' scheduled rebuild could not release its hold", "holder", r.holder, "error", err)
	}
}
