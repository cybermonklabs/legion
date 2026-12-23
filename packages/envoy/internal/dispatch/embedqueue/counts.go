package embedqueue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	coverageFoldInterval   = 10 * time.Second
	coverageFoldJitter     = time.Second
	coverageFoldTimeout    = coverageFoldInterval
	coverageBackoffCeiling = 10 * time.Minute
)

// CoverageFirstBackoff is the first bound of the wait after a failed fill or recount, which
// coverageFirstBackoff starts at: the first retry comes within 10 s, one fold period, so a failure
// that clears at once leaves the counts unfilled, or not recounted, at most that much longer. A
// test can shorten it (ShortenCoverageBackoffForTest) but not lengthen it, so cmd/dispatch refuses
// DISPATCH_TEST_COVERAGE_FILL_BACKOFF above it.
const CoverageFirstBackoff = 10 * time.Second

const coverageRecountTimeout = 80 * time.Second

var (
	coverageFillTimeout  = 160 * time.Second
	coverageFirstBackoff = CoverageFirstBackoff
	coverageFillFailures atomic.Int64
)

func recountSchedule(timeout time.Duration) (interval, jitter time.Duration) {
	if timeout < time.Minute {
		return 10 * time.Minute, time.Minute - timeout
	}
	return 11*time.Minute - timeout, 0
}

const countsLock = `select pg_advisory_xact_lock(hashtext('search-coverage-counts'))`

const foldDeltas = `
	with moved as (delete from search_coverage_deltas returning kind, model, matched, dead, items)
	insert into search_coverage_counts (kind, model, matched, dead, items)
	select kind, model, matched, dead, sum(items)::bigint from moved group by kind, model, matched, dead
	on conflict (kind, model, matched, dead) do update set items = search_coverage_counts.items + excluded.items`

func recountStatement(counted string) string {
	return `
	with counted (kind, model, matched, dead, items) as (` + counted + `),
	     moved as (delete from search_coverage_deltas where kind = any($1::text[])),
	     kept as (select kind, model, matched, dead from search_coverage_counts where kind = any($1::text[]))
	insert into search_coverage_counts (kind, model, matched, dead, items)
	select kind, model, matched, dead, coalesce(counted.items, 0)
	from counted full join kept using (kind, model, matched, dead)
	on conflict (kind, model, matched, dead) do update set items = excluded.items
	where search_coverage_counts.items is distinct from excluded.items`
}

var windowClasses = `
	select (` + windowKindArray + `)[windows.position], windows.model, windows.matched, windows.dead, count(*)
	from (select array_position(` + windowKindArray + `, kind) as position,
	             coalesce(embedding is not null and embedded_hash = content_hash, false) as matched,
	             case when embedding is not null and embedded_hash = content_hash then coalesce(model, '') else '' end as model,
	             dead
	      from embeddings
	      where (` + windowEmbedded + `) or (` + windowUnembedded + `)) windows
	group by windows.position, windows.model, windows.matched, windows.dead`

const issueClasses = `select '` + issueKind + `'::text, model, matched, dead, count(*)
	from search_coverage_issues where has_text group by model, matched, dead`

type countsGroup struct {
	kinds     []string
	statement string
	planned   bool
}

var countsGroups = func() []countsGroup {
	groups := []countsGroup{
		{kinds: []string{issueKind}, statement: recountStatement(issueClasses)},
		{kinds: windowCoverageKinds, statement: recountStatement(windowClasses), planned: true},
	}
	for _, kind := range notIndexedKinds {
		if !kind.kept {
			continue
		}
		groups = append(groups, countsGroup{
			kinds:     []string{kind.kind},
			statement: recountStatement("select '" + kind.kind + "'::text, ''::text, false, false, " + kind.items),
		})
	}
	return groups
}()

const staleIssueKeys = `
	select i.key
	from ` + issueSourceFrom + `
	left join search_coverage_issues s on s.key = i.key and s.key > $1
	where i.key > $1
	  and s.inputs is distinct from search_coverage_issue_inputs(` + issueSource + `, i.created_at, e.id, e.xmin)
	order by i.key
	limit $2`

const goneIssueKeys = `
	select s.key from search_coverage_issues s
	where s.key > $1 and not exists (select 1 from issues i where i.key = s.key)
	order by s.key
	limit $2`

const refreshIssues = `select count(*) from (select search_coverage_issue_refresh(k) from unnest($1::text[]) as k order by k) refreshed`

const markFilled = `insert into search_coverage_filled (done_at) values (now()) on conflict (id) do nothing`

const countsFilled = `select exists (select 1 from search_coverage_filled where id)`

var errFillTimedOut = errors.New("the search coverage counts fill ran past its timeout")

var errFillMadeToFail = errors.New("the search coverage counts fill was made to fail (DISPATCH_TEST_COVERAGE_FILL_FAILURES)")

func countsTransaction(ctx context.Context, c clock.Clock, deadline time.Time, database *store.Store, locked bool, fn func(pgx.Tx) error) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), coverageRollbackTimeout)
		defer cancel()
		_ = tx.Rollback(rollback)
	}()
	setup, failed := store.StatementTimeoutSetting(deadline.Sub(c.Now())), "bound the statements"
	if locked {
		setup, failed = setup+"; "+countsLock, "bound the statements and take the counts lock"
	}
	if _, err := tx.Exec(ctx, setup); err != nil {
		return fmt.Errorf("%s: %w", failed, err)
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (d CountsDeps) fold(ctx context.Context) error {
	c := d.clock()
	deadline := c.Now().Add(coverageFoldTimeout)
	ctx, cancel := c.WithDeadline(ctx, deadline)
	defer cancel()
	return countsTransaction(ctx, c, deadline, d.Store, true, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, foldDeltas); err != nil {
			return fmt.Errorf("fold the coverage counts: %w", err)
		}
		return nil
	})
}

const coverageRefreshBatch = 10

func refreshIssueStates(ctx context.Context, c clock.Clock, deadline time.Time, database *store.Store) error {
	var keys []string
	for _, find := range []string{staleIssueKeys, goneIssueKeys} {
		after := ""
		for {
			if err := countsTransaction(ctx, c, deadline, database, false, func(tx pgx.Tx) error {
				rows, err := tx.Query(ctx, find, after, coverageStatementRows)
				if err != nil {
					return err
				}
				keys, err = pgx.AppendRows(keys[:0], rows, pgx.RowTo[string])
				return err
			}); err != nil {
				return fmt.Errorf("find the issues' coverage states to refresh: %w", err)
			}
			for batch := range slices.Chunk(keys, coverageRefreshBatch) {
				if err := countsTransaction(ctx, c, deadline, database, false, func(tx pgx.Tx) error {
					_, err := tx.Exec(ctx, refreshIssues, batch)
					return err
				}); err != nil {
					return fmt.Errorf("refresh the issues' coverage states: %w", err)
				}
			}
			if len(keys) < coverageStatementRows {
				break
			}
			after = keys[len(keys)-1]
		}
	}
	return nil
}

func recountGroups(ctx context.Context, c clock.Clock, deadline time.Time, database *store.Store, fill bool) error {
	if err := refreshIssueStates(ctx, c, deadline, database); err != nil {
		return err
	}
	for position, group := range countsGroups {
		last := fill && position == len(countsGroups)-1
		if err := countsTransaction(ctx, c, deadline, database, true, func(tx pgx.Tx) error {
			if group.planned {
				if err := planCoverage(ctx, tx); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, group.statement, group.kinds); err != nil {
				return err
			}
			if last {
				if _, err := tx.Exec(ctx, markFilled); err != nil {
					return fmt.Errorf("record the fill: %w", err)
				}
			}
			return nil
		}); err != nil {
			return fmt.Errorf("recount %s: %w", strings.Join(group.kinds, ", "), err)
		}
	}
	return nil
}

func (d CountsDeps) recount(ctx context.Context) error {
	c, bound := d.clock(), cmp.Or(d.recountBound, coverageRecountTimeout)
	started := c.Now()
	deadline := started.Add(bound)
	ctx, cancel := c.WithDeadline(ctx, deadline)
	defer cancel()
	d.log().Info("dispatch embedqueue: coverage counts recount started", "timeout", bound)
	if err := recountGroups(ctx, c, deadline, d.Store, false); err != nil {
		return err
	}
	d.log().Info("dispatch embedqueue: coverage counts recounted", "elapsed_ms", c.Now().Sub(started).Milliseconds())
	return nil
}

// FillCoverage fills the coverage counts on database as the counts loop's first run does
// (CountsDeps.fill), on the wall clock, under coverageFillTimeout, and logging to slog.Default().
func FillCoverage(ctx context.Context, database *store.Store) error {
	return CountsDeps{Store: database}.fill(ctx)
}

func (d CountsDeps) fill(ctx context.Context) error {
	c, bound := d.clock(), cmp.Or(d.fillBound, coverageFillTimeout)
	started := c.Now()
	deadline := started.Add(bound)
	fillCtx, cancel := c.WithDeadline(ctx, deadline)
	defer cancel()
	d.log().Info("dispatch embedqueue: coverage counts fill started", "timeout", bound)
	if coverageFillFailures.Load() > 0 && coverageFillFailures.Add(-1) >= 0 {
		return errFillMadeToFail
	}
	if err := recountGroups(fillCtx, c, deadline, d.Store, true); err != nil {
		return fillFailed(ctx, fillCtx, bound, err)
	}
	d.log().Info("dispatch embedqueue: coverage counts filled", "elapsed_ms", c.Now().Sub(started).Milliseconds())
	return nil
}

func fillFailed(ctx, fillCtx context.Context, bound time.Duration, err error) error {
	if ctx.Err() == nil && (errors.Is(fillCtx.Err(), context.DeadlineExceeded) || store.ReadCancellation(ctx, err) == store.TimedOut) {
		return fmt.Errorf("%w (%s): %w", errFillTimedOut, bound, err)
	}
	return err
}

// CountsDeps are what the counts loop runs with.
type CountsDeps struct {
	Store                                    *store.Store
	Serving                                  <-chan struct{}
	Clock                                    clock.Clock
	Logger                                   *slog.Logger
	fillBound, recountBound                  time.Duration
	foldRandom, recountRandom, backoffRandom func() float64
	waiting                                  func(until time.Time)
}

func (d CountsDeps) clock() clock.Clock {
	if d.Clock == nil {
		return clock.Real()
	}
	return d.Clock
}

func (d CountsDeps) log() *slog.Logger {
	if d.Logger == nil {
		return slog.Default()
	}
	return d.Logger
}

func orFloat64(random func() float64) func() float64 {
	if random == nil {
		return rand.Float64
	}
	return random
}

// RunCounts waits for deps.Serving, after the server listens and its process registry admits
// it. Startup does not wait for the counts. It fills if no fill has finished (fillUnlessFilled)
// or recounts at once otherwise, folds deltas after coverageFoldInterval plus up to
// coverageFoldJitter, and schedules each recount from the preceding start (recountGap and
// coverageRecountTimeout). A successful recount includes writes the triggers missed. Fill,
// fold and recount take turns across processes on countsLock, not a duty lease. Waits use
// deps' clock (CountsDeps.Clock); ctx ending stops the loop.
//
// A fill that fails, or that reaches its timeout, is logged at ERROR and run again after a capped
// exponential backoff with full jitter (CountsDeps.backoff), until one ends; a stop that cuts a
// fill off leaves the counts not filled, and the next start fills again. A failed recount is logged
// at ERROR and run again after the same backoff, which a recount that ends resets, so a recount its
// bound outgrows runs at most every 10 minutes; the folds go on meanwhile. A failed fold is logged
// at ERROR and runs again at the next period. Cmd/dispatch starts it at every start, with an
// embedder or with none, since the counts follow every write whatever embeds.
func RunCounts(ctx context.Context, deps CountsDeps) {
	select {
	case <-ctx.Done():
		return
	case <-deps.Serving:
	}
	ctx = poolguard.ForConcurrentWorker(ctx)
	c := deps.clock()
	foldRandom, recountRandom, backoff := orFloat64(deps.foldRandom), orFloat64(deps.recountRandom), deps.backoff()
	filledAt, ok := deps.fillUnlessFilled(ctx)
	if !ok {
		return
	}
	nextFold := c.Now().Add(foldGap(foldRandom))
	nextRecount := c.Now()
	if !filledAt.IsZero() {
		nextRecount = filledAt.Add(recountGap(recountRandom, coverageRecountTimeout))
	}
	recountFailures := 0
	for {
		recount := !nextRecount.After(nextFold)
		due := nextFold
		if recount {
			due = nextRecount
		}
		if !deps.wait(ctx, due) {
			return
		}
		started := c.Now()
		if !recount {
			if err := deps.fold(ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				deps.log().Error("dispatch embedqueue: coverage counts fold failed; it runs again at the next period", "error", err)
			}
			nextFold = started.Add(foldGap(foldRandom))
			continue
		}
		if err := deps.recount(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			recountFailures++
			wait := backoff.Wait(recountFailures)
			deps.log().Error("dispatch embedqueue: coverage counts recount failed; it runs again later",
				"error", err, "elapsed_ms", c.Now().Sub(started).Milliseconds(), "retryIn", wait)
			nextRecount = c.Now().Add(wait)
			continue
		}
		recountFailures = 0
		nextRecount = started.Add(recountGap(recountRandom, coverageRecountTimeout))
	}
}

func (d CountsDeps) fillUnlessFilled(ctx context.Context) (filledAt time.Time, ok bool) {
	c, backoff := d.clock(), d.backoff()
	for failures := 0; ; {
		started := c.Now()
		var filled bool
		err := d.Store.Pool.QueryRow(ctx, countsFilled).Scan(&filled)
		switch {
		case err == nil && filled:
			return time.Time{}, true
		case err == nil:
			err = d.fill(ctx)
		default:
			err = fmt.Errorf("read whether the coverage counts are filled: %w", err)
		}
		if ctx.Err() != nil {
			return time.Time{}, false
		}
		if err == nil {
			return started, true
		}
		failures++
		wait := backoff.Wait(failures)
		d.log().Error("dispatch embedqueue: coverage counts fill failed; it runs again later",
			"error", err, "elapsed_ms", c.Now().Sub(started).Milliseconds(), "timed_out", errors.Is(err, errFillTimedOut), "retryIn", wait)
		if !d.wait(ctx, c.Now().Add(wait)) {
			return time.Time{}, false
		}
	}
}

func (d CountsDeps) backoff() retry.Backoff {
	return retry.Backoff{
		Base:   coverageFirstBackoff,
		Cap:    coverageBackoffCeiling,
		Jitter: retry.DrawBelowCeiling(orFloat64(d.backoffRandom)),
	}
}

func foldGap(random func() float64) time.Duration {
	return coverageFoldInterval + time.Duration(random()*float64(coverageFoldJitter))
}

func recountGap(random func() float64, timeout time.Duration) time.Duration {
	interval, jitter := recountSchedule(timeout)
	return interval + time.Duration(random()*float64(jitter))
}

func (d CountsDeps) wait(ctx context.Context, until time.Time) bool {
	if d.waiting != nil {
		d.waiting(until)
	}
	c := d.clock()
	err := c.Sleep(ctx, max(until.Sub(c.Now()), 0))
	return err == nil && ctx.Err() == nil
}
