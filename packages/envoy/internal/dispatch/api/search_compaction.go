package api

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// bm25CompactionLease names the lease each tick of the bm25 compaction runs under, so one process
// at a time steps the indexes: a second would run a step on the same index, wait on the first's
// maintenance lock until its lock_timeout refused it, and keep a back-off of its own. It is listed
// in store.LeasePoolSize's comment.
const bm25CompactionLease = "bm25-compaction"

// bm25CompactionInterval is the wait before the next tick after a tick that ran no pass, and
// bm25CompactionStep the wait after one that did, since the index may hold more to merge. The
// worker spilled a level-0 segment of each text index about every 22 documents of 12 KB in a burst,
// so ten seconds of such a burst leaves a few segments more for a search to read until the next
// tick; an idle tick costs a read of each index's levels and a step that finds nothing.
const (
	bm25CompactionInterval = 10 * time.Second
	bm25CompactionStep     = 2 * time.Second
)

// bm25CompactionBounds bound each read of an index's levels and of the rebuilds' record
// (store.ReadBM25Index), and store.BM25StepBounds each step (store.CompactBM25Step). Postgres ends
// a statement past its bound, and a merge ended so publishes nothing and leaves the index as it
// was; a read needs far less than a step. A wait for another session's lock past 100 ms is
// refused: the index's maintenance lock, which a VACUUM of search_items holds over each bm25
// index's whole bulk delete, and the index's own lock. On the burst fixture a level-0 merge of
// eight segments took 74-86 ms, reading 494-940 pages.
var bm25CompactionBounds = store.BM25Bounds{Statement: 2 * time.Second, Lock: 100 * time.Millisecond}

// bm25CompactionQuiet is how long a session must have run before a step or a rebuild runs on it:
// each step's transaction, and each rebuild's session before its REINDEX, reads the age of its own
// backend (pg_stat_activity.backend_start) and does nothing on one younger (store.ErrBM25Quiet). A
// Cloud SQL failover gives Dispatch a new primary with cold caches while the Dispatch process keeps
// running, and the new primary may be a standby promoted while it ran, whose postmaster is old;
// what it always gives Dispatch is new sessions. Verification c-cold-index (LINUX-2878) emulates
// the failover with a new postmaster and holds every transaction to 2.5 s from its start to the end
// of the window the cold case judges (scripts/short-transactions.sh cold-case, loadtest/README.md
// "The cold cases"): recovery and the client's reconnect, which the case allows 300 s
// (--reconnect-limit), then a fresh measured load of DEFAULT_DURATION_S, 720 s, then its 5 s tail
// and the statements read after it, about 1,031 s at the most. A merge in that window reads its
// segments from the cold cache and may pass 2.5 s, so none runs there; 20 minutes covers the
// 1,031 s with three minutes for the reads after the tail. The shared pool closes a connection
// after an hour of life or 30 minutes idle (pgxpool's defaults, which store.Open keeps), so a
// connection reused by the ticks spends most of its life past the period.
const bm25CompactionQuiet = 20 * time.Minute

// After a step times out, the index waits before its next step: bm25BackoffFirst after the first
// timeout, twice the last wait after each later one, at most bm25BackoffMax. A merge that cannot
// finish within the statement timeout would otherwise cost each tick that bound and finish nothing.
// A larger merge's back-off holds off the index's larger merges alone: a step of a full level 0
// runs through it, since pg_textsearch merges the lowest full level first. A level-0 merge's
// back-off holds off every step of the index, since its level 0 is what times out; its segments
// then pile up as merge debt, which a rebuild clears. The waits are this process's own: a process
// that takes the lease next tries the merge once, and backs off on its own.
const (
	bm25BackoffFirst = time.Minute
	bm25BackoffMax   = time.Hour
)

// A tick rebuilds concurrently (store.RebuildSearchIndex) an index a step of which timed out
// (bm25Compaction.owed) when its merge debt (store.BM25Index.Debt) is at least bm25RebuildDebt and
// no rebuild of it finished within bm25RebuildInterval, or at least bm25RebuildUrgentDebt and none
// within bm25RebuildUrgentInterval. The windows are read from search_index_rebuilds on the
// database's clock (store.SearchIndexesRebuiltWithin), so they hold across restarts and processes.
// Each segment of debt costs every search that reads the index a lookup of each word: on the burst
// fixture, the bm25 read of a two-word question read about 10 more pages cold for each segment,
// 1,125 pages over 53 segments against 513 over 6 after a rebuild, which at production's 0.687 ms
// a page is about 7 ms a segment. A rebuild at production's size runs minutes idle and more under
// load. On a 160 MB index at the recipe's write rate, merges under a 4.5 s bound left no debt in
// an hour, and nine of ten level-1 merges finished within it, so a small debt is rare and worth a
// rebuild once a day: eight segments cost under 60 ms of a cold read. A debt of 48, about 340 ms,
// is a level whose merges keep timing out, and is worth a rebuild every six hours.
const (
	bm25RebuildDebt           = 8
	bm25RebuildInterval       = 24 * time.Hour
	bm25RebuildUrgentDebt     = 48
	bm25RebuildUrgentInterval = 6 * time.Hour
)

// bm25RebuildRetry is the least time between two rebuilds this process starts, so a rebuild that
// failed, or that another session's key held off (store.ErrSearchIndexBuildHeld), is tried again at
// most once a minute, as the background build of the search indexes is (SearchIndexBuildRetry).
const bm25RebuildRetry = time.Minute

// bm25Outcome is what a step of an index came to, as its log line names it.
type bm25Outcome string

const (
	bm25Passed      bm25Outcome = "passed"
	bm25NothingToDo bm25Outcome = "nothing to do"
	bm25TimedOut    bm25Outcome = "timed out"
	bm25LockRefused bm25Outcome = "lock refused"
	bm25Failed      bm25Outcome = "failed"
	// bm25BackingOff is an index a tick did not step, a back-off holding it off, and bm25Quiet one
	// whose step's session was younger than bm25CompactionQuiet. Neither writes a line.
	bm25BackingOff bm25Outcome = "backing off"
	bm25Quiet      bm25Outcome = "quiet"
)

// bm25Pass is one index's part of a tick: the levels read before its step, whether they said the
// step merges level 0, the levels after it, the step's time and outcome, and the back-off a
// timed-out step set.
type bm25Pass struct {
	index         string
	levelZero     bool
	before, after store.BM25Index
	took          time.Duration
	outcome       bm25Outcome
	err           error
	backoff       time.Duration
}

// bm25Backoff is an index's back-off: the wait it last set, when the index may step again, and
// whether a level-0 merge set it, which holds off every step and not only the larger merges.
type bm25Backoff struct {
	wait      time.Duration
	until     time.Time
	levelZero bool
}

// bm25Compaction is the state the ticks of RunBM25Compaction keep: each index's back-off, the last
// pass each index logged, and the rebuild this process runs, if any.
type bm25Compaction struct {
	database *store.Store
	clock    clock.Clock
	// steps bound each step, reads each read of an index's levels and of the rebuilds' record:
	// bm25CompactionBounds, unless a test shortens a step's.
	steps, reads store.BM25Bounds
	// debt and interval are bm25RebuildDebt and bm25RebuildInterval, urgentDebt and
	// urgentInterval bm25RebuildUrgentDebt and bm25RebuildUrgentInterval.
	debt, urgentDebt         int
	interval, urgentInterval time.Duration
	// buildMemory is the memory a rebuild gathers a segment in (store.SearchIndexBuildMemory),
	// which a debt reading takes a fresh build's segments from.
	buildMemory int64
	// quiet is bm25CompactionQuiet, unless a test that steps at once shortens it.
	quiet   time.Duration
	backoff map[string]bm25Backoff
	logged  map[string]bm25Pass
	// rebuildCtx is the context a rebuild runs on: the loop's, with transaction tracking of its
	// own, since it runs beside the ticks.
	rebuildCtx context.Context
	rebuilding sync.WaitGroup
	mu         sync.Mutex
	running    bool
	lastStart  time.Time
}

func newBM25Compaction(ctx context.Context, database *store.Store, c clock.Clock) *bm25Compaction {
	return &bm25Compaction{
		database: database, clock: c, steps: store.BM25StepBounds, reads: bm25CompactionBounds,
		debt: bm25RebuildDebt, interval: bm25RebuildInterval, urgentDebt: bm25RebuildUrgentDebt, urgentInterval: bm25RebuildUrgentInterval,
		buildMemory: store.SearchIndexBuildMemory, quiet: bm25CompactionQuiet,
		backoff: map[string]bm25Backoff{}, logged: map[string]bm25Pass{},
		rebuildCtx: store.WithTransactionTracking(ctx),
	}
}

// RunBM25Compaction compacts the bm25 indexes of search_items, which compact manually
// (20261216004846), until ctx ends. The boot starts it in every process
// (cmd/dispatch/startup_store_loops.go). Its ticks are duty.RunLeasedAfterEachPass's under
// bm25CompactionLease: bm25CompactionStep after a tick that ran a pass, bm25CompactionInterval
// after one that did not, and the full interval after a tick another process's lease held. A tick
// in which a step's session was younger than bm25CompactionQuiet starts no rebuild.
//
// A tick reads which indexes are built, steps each built one (bm25Compaction.step), each read and
// step a transaction of its own under bm25CompactionBounds and store.BM25StepBounds, and then starts at
// most one rebuild: of the first index a cut-off rebuild left an INVALID copy of, else of the index
// that owes the most (bm25Compaction.owed) and whose debt and last rebuild call for one (the
// triggers at bm25RebuildDebt) through store.RebuildSearchIndex. The rebuild runs beside the ticks, one at
// a time in this process, and SearchIndexLockKey keeps it apart from every other build or rebuild;
// a process stopping in mid-rebuild leaves its statement to run on, as a build's does. It waits for
// the rebuild it started before it returns.
func RunBM25Compaction(ctx context.Context, database *store.Store, leases duty.Leases) {
	c := newBM25Compaction(ctx, database, clock.Real())
	ticks := store.WithTransactionTracking(ctx)
	duty.RunLeasedAfterEachPass(ticks, leases, bm25CompactionLease, bm25CompactionInterval, func(ctx context.Context, _ time.Duration) time.Duration {
		if slices.ContainsFunc(c.tick(ctx).passes, func(pass bm25Pass) bool { return pass.outcome == bm25Passed }) {
			return bm25CompactionStep
		}
		return bm25CompactionInterval
	})
	c.rebuilding.Wait()
}

// bm25Tick is what a tick did: each built index's pass, in store.SearchBM25Indexes' order, and the
// index whose rebuild it started, if it started one.
type bm25Tick struct {
	passes  []bm25Pass
	rebuild string
}

// tick steps each built bm25 index once and starts a rebuild where one is owed.
func (c *bm25Compaction) tick(ctx context.Context) bm25Tick {
	var tick bm25Tick
	missing, err := c.database.MissingSearchIndexes(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error(bm25CompactionReadFailedLine, "error", err)
		}
		return tick
	}
	for _, index := range store.SearchBM25Indexes() {
		if missing.Has(index) {
			continue
		}
		pass := c.step(ctx, index)
		if ctx.Err() != nil {
			return tick
		}
		c.log(pass)
		tick.passes = append(tick.passes, pass)
	}
	if slices.ContainsFunc(tick.passes, func(pass bm25Pass) bool { return pass.outcome == bm25Quiet }) {
		return tick
	}
	tick.rebuild = c.rebuildOwed(ctx, tick.passes)
	return tick
}

// step reads index's levels, steps it unless a back-off holds it off or its step's session is
// younger than the quiet period (store.ErrBM25Quiet), and reads its levels again.
// A larger merge's back-off lets a step of a full level 0 through, since pg_textsearch merges the
// lowest full level first (store.BM25Index.LevelZeroFull); a level-0 merge's holds off every step.
// A timed-out step sets or doubles the index's back-off, of its own kind; a larger merge that
// passed, a level-0 merge that passed after a level-0 back-off, or a step with nothing to do ends
// it.
func (c *bm25Compaction) step(ctx context.Context, index string) bm25Pass {
	pass := bm25Pass{index: index}
	before, err := c.database.ReadBM25Index(ctx, index, c.reads)
	if err != nil {
		pass.outcome, pass.err = classifyBM25Error(err), err
		return pass
	}
	pass.before, pass.after, pass.levelZero = before, before, before.LevelZeroFull()
	backoff, backingOff := c.backoff[index]
	if backingOff && c.clock.Now().Before(backoff.until) && (backoff.levelZero || !pass.levelZero) {
		pass.outcome = bm25BackingOff
		return pass
	}
	started := time.Now()
	ran, err := c.database.CompactBM25Step(ctx, index, c.steps, c.quiet)
	pass.took = time.Since(started)
	switch {
	case err != nil:
		pass.outcome, pass.err = classifyBM25Error(err), err
	case ran:
		pass.outcome = bm25Passed
	default:
		pass.outcome = bm25NothingToDo
	}
	if pass.outcome == bm25Quiet {
		return pass
	}
	switch {
	case pass.outcome == bm25TimedOut:
		next := nextBM25Backoff(backoff, c.clock.Now(), pass.levelZero)
		c.backoff[index] = next
		pass.backoff = next.wait
	case pass.outcome == bm25NothingToDo || (pass.outcome == bm25Passed && (!pass.levelZero || backoff.levelZero)):
		delete(c.backoff, index)
	}
	if after, err := c.database.ReadBM25Index(ctx, index, c.reads); err == nil {
		pass.after = after
	}
	return pass
}

// nextBM25Backoff is the back-off a step that timed out at now sets, a level-0 merge's where
// levelZero, where last is the one set before it, the zero bm25Backoff where none:
// bm25BackoffFirst, else twice last's wait, at most bm25BackoffMax.
func nextBM25Backoff(last bm25Backoff, now time.Time, levelZero bool) bm25Backoff {
	wait := bm25BackoffFirst
	if last.wait > 0 {
		wait = min(2*last.wait, bm25BackoffMax)
	}
	return bm25Backoff{wait: wait, until: now.Add(wait), levelZero: levelZero}
}

// classifyBM25Error names what err ended a read or a step with: a session younger than the quiet
// period (store.ErrBM25Quiet), its statement_timeout (57014), its lock_timeout (55P03), or anything
// else.
func classifyBM25Error(err error) bm25Outcome {
	switch {
	case errors.Is(err, store.ErrBM25Quiet):
		return bm25Quiet
	case store.IsLockNotAvailable(err):
		return bm25LockRefused
	case store.TryEndedAtBound(err):
		return bm25TimedOut
	}
	return bm25Failed
}

// log writes pass's line: every step that merged, timed out, was refused or failed, and a step
// with nothing to do whose levels differ from the last line of its index, so an idle index writes
// one line and not one a tick. A pass whose index backs off or is quiet writes none.
func (c *bm25Compaction) log(pass bm25Pass) {
	if pass.outcome == bm25BackingOff || pass.outcome == bm25Quiet {
		return
	}
	last, logged := c.logged[pass.index]
	if pass.outcome == bm25NothingToDo && logged && last.outcome == bm25NothingToDo &&
		slices.Equal(last.after.Levels, pass.after.Levels) {
		return
	}
	c.logged[pass.index] = pass
	merge := "larger"
	if pass.levelZero {
		merge = "level 0"
	}
	attrs := []any{"index", pass.index, "outcome", string(pass.outcome), "merge", merge,
		"levels_before", pass.before.Levels.Trimmed(), "levels_after", pass.after.Levels.Trimmed(),
		"segments_per_level", pass.before.PerLevel, "size", pass.after.Size, "debt", pass.after.Debt(c.buildMemory), "took", pass.took.Round(time.Millisecond).String()}
	switch {
	case pass.backoff > 0:
		slog.Warn(bm25CompactionPassLine, append(attrs, "backoff", pass.backoff.String(), "error", pass.err)...)
	case pass.outcome == bm25Failed:
		slog.Error(bm25CompactionPassLine, append(attrs, "error", pass.err)...)
	case pass.err != nil:
		slog.Warn(bm25CompactionPassLine, append(attrs, "error", pass.err)...)
	default:
		slog.Info(bm25CompactionPassLine, attrs...)
	}
}

// rebuildOwed starts the rebuild passes owe, if one is owed, no rebuild of this process runs, and
// none started within bm25RebuildRetry, and answers its index, or "" where it started none: of the
// first index a cut-off rebuild left a copy of, which the rebuild drops before it builds the index
// again, else of the index that owes the most (owed) among those that owe at least c.debt with no
// rebuild finished within c.interval, or at least c.urgentDebt with none within c.urgentInterval.
// A failed read of the leftovers is logged, and the debt alone decides; a failed read of the
// rebuilds' record is logged, and no index is rebuilt for its debt.
func (c *bm25Compaction) rebuildOwed(ctx context.Context, passes []bm25Pass) string {
	c.mu.Lock()
	idle := !c.running && (c.lastStart.IsZero() || c.clock.Now().Sub(c.lastStart) >= bm25RebuildRetry)
	c.mu.Unlock()
	if !idle {
		return ""
	}
	index, why, debt := "", "", 0
	leftovers, err := c.database.SearchIndexRebuildLeftovers(ctx)
	if err != nil && ctx.Err() == nil {
		slog.Error(bm25CompactionReadFailedLine, "error", err)
	}
	if len(leftovers) > 0 {
		index, why = leftovers[0], "a cut-off rebuild left an INVALID copy of it"
	} else if slices.ContainsFunc(passes, func(pass bm25Pass) bool { return c.owed(pass) >= max(c.debt, 1) }) {
		day, err := c.database.SearchIndexesRebuiltWithin(ctx, c.interval, c.reads)
		var urgentWindow []string
		if err == nil {
			urgentWindow, err = c.database.SearchIndexesRebuiltWithin(ctx, c.urgentInterval, c.reads)
		}
		if err != nil {
			if ctx.Err() == nil {
				slog.Error(bm25CompactionReadFailedLine, "error", err)
			}
			return ""
		}
		for _, pass := range passes {
			owed := c.owed(pass)
			due := owed >= max(c.debt, 1) && !slices.Contains(day, pass.index)
			urgent := owed >= max(c.urgentDebt, 1) && !slices.Contains(urgentWindow, pass.index)
			if (due || urgent) && owed > debt {
				index, why, debt = pass.index, "its merge debt reached a threshold while a step of it timed out", owed
			}
		}
	}
	if index == "" {
		return ""
	}
	c.mu.Lock()
	c.running, c.lastStart = true, c.clock.Now()
	c.mu.Unlock()
	slog.Info(bm25RebuildStartLine, "index", index, "why", why, "debt", debt, "threshold", c.debt)
	c.rebuilding.Go(func() {
		defer func() {
			c.mu.Lock()
			c.running = false
			c.mu.Unlock()
		}()
		started := time.Now()
		err := c.database.RebuildSearchIndex(c.rebuildCtx, index, c.reads, c.quiet)
		switch {
		case err == nil:
			levels, readErr := c.database.ReadBM25Index(c.rebuildCtx, index, c.reads)
			slog.Info(bm25RebuildEndLine, "index", index, "took", time.Since(started).Round(time.Millisecond).String(),
				"levels", levels.Levels.Trimmed(), "read_error", readErr)
		case c.rebuildCtx.Err() != nil:
		case errors.Is(err, store.ErrSearchIndexBuildHeld):
			slog.Info(bm25RebuildHeldLine, "index", index, "retry", bm25RebuildRetry.String())
		case errors.Is(err, store.ErrBM25Quiet):
			slog.Info(bm25RebuildQuietLine, "index", index, "retry", bm25RebuildRetry.String())
		default:
			slog.Error(bm25RebuildFailedLine, "index", index, "error", err, "retry", bm25RebuildRetry.String())
		}
	})
	return index
}

// owed is the merge debt pass's index owes a rebuild: its debt after the pass where a step of the
// index timed out and no later step ended its back-off, else none. A burst that outruns the ticks
// leaves level 0 past its share while each level-0 merge still passes: on the burst fixture a tick
// merged eight of 23 level-0 segments in 0.1 s and left a debt of 8, and the next two ticks cleared
// it. Debt alone would rebuild after every such burst, a rebuild that runs minutes at production's
// size; a merge that times out leaves debt that no tick clears.
func (c *bm25Compaction) owed(pass bm25Pass) int {
	if _, backingOff := c.backoff[pass.index]; !backingOff {
		return 0
	}
	return pass.after.Debt(c.buildMemory)
}

// The lines the bm25 compaction writes: each pass, a failed read of which indexes are built or of
// the leftovers, and a rebuild's start, end, hold-off by another session's key or by its session's
// quiet period, and failure.
const (
	bm25CompactionPassLine       = "dispatch: bm25 compaction pass"
	bm25CompactionReadFailedLine = "dispatch: the bm25 compaction could not read the search indexes; trying again at the next tick"
	bm25RebuildStartLine         = "dispatch: rebuilding a bm25 index concurrently"
	bm25RebuildEndLine           = "dispatch: rebuilt a bm25 index concurrently"
	bm25RebuildHeldLine          = "dispatch: another session holds the search index build's advisory lock, so the bm25 index was not rebuilt; trying again later"
	bm25RebuildQuietLine         = "dispatch: the rebuild's session started within the quiet period, so the bm25 index was not rebuilt; trying again later"
	bm25RebuildFailedLine        = "dispatch: the concurrent rebuild of a bm25 index failed; trying again later"
)
