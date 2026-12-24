package refs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// BacklinkSweepLease is the lease the sweep runs under (duty.ExclusiveAttempt), whatever the
// definition: one sweep at a time across the processes, and one in each BacklinkSweepPeriod.
const BacklinkSweepLease = "backlink-count-sweep"

// BacklinkSweepPeriod is how often the sweep runs: once a day.
const BacklinkSweepPeriod = 24 * time.Hour

const backlinkSweepReason = "sweep"

const backlinkSweepRankSQL = backlinkIssueLinksSQL + `
	select k.key from (
		select i.key, coalesce(links.n, 0) as n, false as gone from public.issues i
		left join links on links.key = i.key
		union all
		select distinct c.issue_key, 0, true from public.issue_backlink_counts c
		where c.definition_id = $1 and not exists (select 1 from public.issues i where i.key = c.issue_key)
	) k
	order by k.gone, k.n desc, k.key collate "C"`

const (
	backlinkSweepRetry    = time.Minute
	backlinkSweepRetryMax = time.Hour
)

// RunBacklinkSweep runs the sweep of the definition identity holds until ctx ends, under leases'
// lease BacklinkSweepLease once in each BacklinkSweepPeriod across the processes
// (duty.ExclusiveAttempt), the first attempt at its start: an attempt that finds the period swept
// already, by itself or by another process, waits for the next period. A period is served only by
// a sweep that ended (BacklinkIdentity.sweep). After a sweep that stopped, a process that holds no
// definition, a lease another process holds, or a lease or record it could not read, it tries
// again after backlinkSweepRetry, in the same period, until one attempt serves it. After an
// attempt the definition's unended fill held, it tries again at the fill's end, or after
// backlinkSweepRetry where that comes first. A sweep leaves an issue whose comparison the count's
// statement bound ended (SQLSTATE 57014), as it leaves one another worker's claim holds, counts it
// in the line of its end, and goes on, so that issue does not stop it; the next day's sweep
// compares it again.
func RunBacklinkSweep(ctx context.Context, identity *BacklinkIdentity, leases duty.Leases) {
	runBacklinkSweepOn(ctx, clock.Real(), identity, leases)
}

func runBacklinkSweepOn(ctx context.Context, c clock.Clock, identity *BacklinkIdentity, leases duty.Leases) {
	ctx = poolguard.WithTransactionTracking(ctx)
	retry := duty.Backoff{First: backlinkSweepRetry, Max: backlinkSweepRetryMax}
	for ctx.Err() == nil {
		identity.filled.clear()
		due := c.Now()
		var wait time.Duration
		unfilled := false
		switch duty.ExclusiveAttempt(ctx, identity.log, leases, BacklinkSweepLease, due, BacklinkSweepPeriod, func(ctx context.Context) bool {
			var ended bool
			ended, unfilled = identity.sweep(ctx)
			return ended
		}) {
		case duty.Ran, duty.AlreadyServed:
			retry.Reset()
			wait = due.Add(BacklinkSweepPeriod).Sub(c.Now())
		default:
			wait = min(retry.Next(), duty.PeriodEnd(due, BacklinkSweepPeriod).Sub(c.Now()))
		}
		var filled <-chan struct{}
		if unfilled {
			filled = identity.filled
		}
		timer := c.NewTimer(wait)
		select {
		case <-ctx.Done():
		case <-timer.C():
		case <-filled:
		}
		timer.Stop()
	}
}

// SweepBacklinksOnce is one sweep of the definition identity holds under leases' lease
// BacklinkSweepLease, outside the sweep's daily period: the sweep POST /api/v1/_test/backlink-sweep
// runs, which a check makes after the sweep at the process's start has served the day. Its period
// of zero is the lease's mutual exclusion and nothing else (duty.ExclusiveAttempt), so no other
// sweep, of this process's loop or of another process, runs beside it, and it reads and records no
// period. It answers Ran for a sweep that ended, Incomplete for one that stopped or that the
// definition's unended fill held, and NotRun where another sweep held the lease or the lease could
// not be taken.
func SweepBacklinksOnce(ctx context.Context, identity *BacklinkIdentity, leases duty.Leases) duty.Outcome {
	return duty.ExclusiveAttempt(poolguard.WithTransactionTracking(ctx), identity.log, leases, BacklinkSweepLease, time.Time{}, 0, func(ctx context.Context) bool {
		ended, _ := identity.sweep(ctx)
		return ended
	})
}

func (i *BacklinkIdentity) sweep(ctx context.Context) (ended, unfilled bool) {
	definition, ok := i.Current()
	if !ok {
		i.refreshForSweep(ctx)
		if definition, ok = i.Current(); !ok {
			i.logger().Info("dispatch: backlink count sweep skipped: the process holds no definition", "process", i.process)
			return false, false
		}
	}
	worker := i.worker(definition)
	_, err := worker.sweep(ctx)
	switch {
	case err == nil:
		return true, false
	case errors.Is(err, errBacklinkUnfilled):
		worker.logger().Info("dispatch: backlink count sweep held: the fill has not ended", "process", worker.Process, "definition", worker.Definition)
		return false, true
	}
	if ctx.Err() == nil {
		worker.logger().Error("dispatch: backlink count sweep", "process", worker.Process, "definition", worker.Definition, "error", err)
		if errors.Is(err, ErrBacklinkCatalogMoved) {
			i.refreshForSweep(ctx)
		}
	}
	return false, false
}

func (i *BacklinkIdentity) refreshForSweep(ctx context.Context) {
	if err := i.Refresh(ctx); err != nil && ctx.Err() == nil {
		i.logger().Error("dispatch: backlink count sweep: refresh the process's definition", "process", i.process, "error", err)
	}
}

type backlinkSwept struct {
	started, ended               time.Time
	compared, parts, marked, cut int
}

type backlinkPartDifference struct {
	part            string
	stored, counted *int
}

var errBacklinkUnfilled = errors.New("the backlink count definition's fill has not ended")

func (w *BacklinkWorker) sweep(ctx context.Context) (backlinkSwept, error) {
	var swept backlinkSwept
	var filled bool
	switch err := w.Pool.QueryRow(ctx, `
		select fill_ended_at is not null from public.issue_backlink_count_definitions where id = $1
	`, w.Definition).Scan(&filled); {
	case errors.Is(err, pgx.ErrNoRows):
		return swept, fmt.Errorf("sweep backlink count definition %s: %w", w.Definition, ErrBacklinkCatalogMoved)
	case err != nil:
		return swept, fmt.Errorf("read the fill of backlink count definition %s: %w", w.Definition, err)
	case !filled:
		return swept, fmt.Errorf("sweep backlink count definition %s: %w", w.Definition, errBacklinkUnfilled)
	}
	switch err := w.Pool.QueryRow(ctx, `
		with now (at) as (select pg_catalog.clock_timestamp())
		update public.issue_backlink_count_definitions d
		set last_sweep_started_at = now.at,
			first_sweep_started_at = case when d.first_sweep_ended_at is null then now.at else d.first_sweep_started_at end
		from now where d.id = $1
		returning now.at
	`, w.Definition).Scan(&swept.started); {
	case errors.Is(err, pgx.ErrNoRows):
		return swept, fmt.Errorf("sweep backlink count definition %s: %w", w.Definition, ErrBacklinkCatalogMoved)
	case err != nil:
		return swept, fmt.Errorf("record the start of the sweep of backlink count definition %s: %w", w.Definition, err)
	}
	w.logger().Info("dispatch: backlink count sweep started", "process", w.Process, "definition", w.Definition, "started_at", swept.started)
	issues, err := w.sweepRank(ctx)
	if err != nil {
		return swept, err
	}
	for _, issue := range issues {
		if err := ctx.Err(); err != nil {
			return swept, err
		}
		compared, parts, differences, err := w.sweepIssue(ctx, issue)
		switch {
		case errors.Is(err, errBacklinkCountCut):
			swept.cut++
			continue
		case err != nil:
			return swept, err
		}
		if compared {
			swept.compared++
			swept.parts += parts
		}
		if len(differences) > 0 {
			swept.marked++
		}
		for _, difference := range differences {
			w.logger().Warn("dispatch: backlink count differs", "definition", w.Definition, "issue", issue, "part", difference.part,
				"stored", backlinkPartText(difference.stored), "counted", backlinkPartText(difference.counted))
		}
	}
	if err := w.Pool.QueryRow(ctx, `
		with now (at) as (select pg_catalog.clock_timestamp())
		update public.issue_backlink_count_definitions d
		set last_sweep_ended_at = now.at, first_sweep_ended_at = coalesce(d.first_sweep_ended_at, now.at)
		from now where d.id = $1
		returning now.at
	`, w.Definition).Scan(&swept.ended); err != nil {
		return swept, fmt.Errorf("record the end of the sweep of backlink count definition %s: %w", w.Definition, err)
	}
	w.logger().Info("dispatch: backlink count sweep ended", "process", w.Process, "definition", w.Definition,
		"started_at", swept.started, "ended_at", swept.ended, "length", swept.ended.Sub(swept.started),
		"issues", swept.compared, "parts", swept.parts, "marked", swept.marked, "cut", swept.cut)
	return swept, nil
}

func (w *BacklinkWorker) sweepRank(ctx context.Context) ([]string, error) {
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin the rank of the issues backlink count definition %s sweeps: %w", w.Definition, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, backlinkSerialSQL); err != nil {
		return nil, fmt.Errorf("keep the rank of the sweep of backlink count definition %s serial: %w", w.Definition, err)
	}
	rows, err := tx.Query(ctx, backlinkSweepRankSQL, w.Definition)
	if err != nil {
		return nil, fmt.Errorf("rank the issues backlink count definition %s sweeps: %w", w.Definition, err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("rank the issues backlink count definition %s sweeps: %w", w.Definition, err)
	}
	if err := w.reach(ctx, backlinkSweepRanked, tx, ""); err != nil {
		return nil, err
	}
	return issues, tx.Commit(ctx)
}

func backlinkPartText(count *int) any {
	if count == nil {
		return "none"
	}
	return *count
}

func (w *BacklinkWorker) sweepIssue(ctx context.Context, issue string) (bool, int, []backlinkPartDifference, error) {
	if backlinkIssueHeld(issue) {
		return false, 0, nil, nil
	}
	if err := w.makeClaim(ctx, issue); err != nil {
		return false, 0, nil, err
	}
	began := time.Now()
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: backlinkCountBegin})
	if err != nil {
		return false, 0, nil, fmt.Errorf("sweep the backlink count of %s: %w", issue, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, backlinkSerialSQL); err != nil {
		return false, 0, nil, fmt.Errorf("keep the sweep of the backlink count of %s serial: %w", issue, err)
	}
	differences, parts, compared, claimed, err := w.sweepIn(ctx, tx, issue)
	if err == nil && len(differences) > 0 {
		err = tx.Commit(ctx)
	}
	switch {
	case err != nil && backlinkRetry(err):
		return false, 0, nil, nil
	case err != nil && w.boundCut(err, issue, began):
		return false, 0, nil, errBacklinkCountCut
	case err != nil:
		return false, 0, nil, err
	}
	if claimed && len(differences) == 0 {
		if err := tx.Rollback(ctx); err != nil {
			return false, 0, nil, fmt.Errorf("let go of the sweep's claim of %s: %w", issue, err)
		}
		if err := w.notifyRelease(ctx, issue); err != nil {
			return false, 0, nil, err
		}
	}
	return compared, parts, differences, nil
}

func (w *BacklinkWorker) sweepIn(ctx context.Context, tx pgx.Tx, issue string) ([]backlinkPartDifference, int, bool, bool, error) {
	if claimed, err := claimBacklinkIssue(ctx, tx, issue); err != nil || !claimed {
		return nil, 0, false, false, err
	}
	if err := w.reach(ctx, backlinkSweepAfterClaim, tx, issue); err != nil {
		return nil, 0, false, true, err
	}
	if err := w.requireCatalog(ctx, tx, issue); err != nil {
		return nil, 0, false, true, err
	}
	var owed, exists bool
	if err := tx.QueryRow(ctx, `
		select public.issue_backlink_owes_issue($2, $1)
			or exists (select 1 from public.issue_backlink_marks m where $1 = any(m.issues)),
			exists (select 1 from public.issues where key = $1)
	`, issue, w.Definition).Scan(&owed, &exists); err != nil {
		return nil, 0, false, true, fmt.Errorf("read what the sweep of %s finds owed: %w", issue, err)
	}
	if owed {
		return nil, 0, false, true, nil
	}
	rows, err := tx.Query(ctx, `
		select part, count from public.issue_backlink_counts where issue_key = $1 and definition_id = $2
	`, issue, w.Definition)
	if err != nil {
		return nil, 0, false, true, fmt.Errorf("read the stored backlink counts of %s: %w", issue, err)
	}
	stored := map[string]int{}
	var part string
	var count int
	if _, err := pgx.ForEachRow(rows, []any{&part, &count}, func() error {
		stored[part] = count
		return nil
	}); err != nil {
		return nil, 0, false, true, fmt.Errorf("read the stored backlink counts of %s: %w", issue, err)
	}
	counted := map[string]int{}
	if exists {
		parts, counts, err := w.parts(ctx, tx, issue)
		if err != nil {
			return nil, 0, false, true, err
		}
		for index, part := range parts {
			counted[part] = counts[index]
		}
	}
	parts := slices.Collect(maps.Keys(stored))
	for part := range counted {
		if _, isStored := stored[part]; !isStored {
			parts = append(parts, part)
		}
	}
	slices.Sort(parts)
	var differences []backlinkPartDifference
	for _, part := range parts {
		storedCount, isStored := stored[part]
		countedCount, isCounted := counted[part]
		if isStored == isCounted && storedCount == countedCount {
			continue
		}
		difference := backlinkPartDifference{part: part}
		if isStored {
			difference.stored = &storedCount
		}
		if isCounted {
			difference.counted = &countedCount
		}
		differences = append(differences, difference)
	}
	if len(differences) > 0 {
		if _, err := tx.Exec(ctx, `select public.issue_backlink_mark_issues(array[$1]::text[], $2)`, issue, backlinkSweepReason); err != nil {
			return nil, 0, false, true, fmt.Errorf("mark %s, whose backlink count differs: %w", issue, err)
		}
		if err := w.reach(ctx, backlinkSweepBeforeCommit, tx, issue); err != nil {
			return nil, 0, false, true, err
		}
	}
	return differences, len(parts), true, true, nil
}

const backlinkCountOwedSQL = `
	select public.issue_backlink_owes_issue($1, $2)
		or exists (select 1 from public.issue_backlink_marks)
		or exists (select 1 from public.issue_backlink_mark_queue q where q.definition_id = $1)`

// BacklinkCountOwed answers whether definition may still count issue again for a write committed
// before the read: what GET /api/v1/_test/backlink-owed answers, for a check that reads a count
// once every write before it is counted. The sweep's own read beside it (sweepIn) is narrower,
// since it skips only an issue the mark loop is sure to count again.
func BacklinkCountOwed(ctx context.Context, q store.Queryer, definition, issue string) (bool, error) {
	var owed bool
	if err := q.QueryRow(ctx, backlinkCountOwedSQL, definition, issue).Scan(&owed); err != nil {
		return false, fmt.Errorf("read whether backlink count definition %s owes %s a count: %w", definition, issue, err)
	}
	return owed, nil
}
