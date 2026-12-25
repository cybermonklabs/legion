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

// BacklinkSweepLease excludes overlapping sweeps across every process and definition.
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

// RunBacklinkSweep compares each definition once per day, retaining unfinished comparisons until
// that day's boundary. Exclusion is shared, but each definition records its own completion.
func RunBacklinkSweep(ctx context.Context, identity *BacklinkIdentity, leases duty.Leases) {
	runBacklinkSweepOn(ctx, clock.Real(), identity, leases)
}

func runBacklinkSweepOn(ctx context.Context, c clock.Clock, identity *BacklinkIdentity, leases duty.Leases) {
	ctx = poolguard.WithTransactionTracking(ctx)
	retry := duty.Backoff{First: backlinkSweepRetry, Max: backlinkSweepRetryMax}
	var progress backlinkSweepProgress
	for ctx.Err() == nil {
		identity.filled.clear()
		due := c.Now()
		end := duty.PeriodEnd(due, BacklinkSweepPeriod)
		definition, ok := identity.Current()
		if !ok {
			identity.refreshForSweep(ctx)
			definition, _ = identity.Current()
		}
		if progress.definition != "" && (progress.definition != definition.ID || !progress.boundary.Equal(end)) {
			if len(progress.remaining) > 0 {
				identity.logger().Warn("dispatch: backlink count sweep incomplete", "definition", progress.definition,
					"unfinished", progress.remaining, "period_end", progress.boundary)
			}
			progress = backlinkSweepProgress{}
			retry.Reset()
		}
		progress.definition, progress.boundary = definition.ID, end
		var wait time.Duration
		unfilled := false
		outcome := duty.ExclusiveAttemptForPeriod(ctx, identity.log, leases, BacklinkSweepLease, backlinkSweepPeriodKey(definition.ID),
			due, BacklinkSweepPeriod, func(ctx context.Context) bool {
				if definition.ID == "" {
					identity.logger().Info("dispatch: backlink count sweep skipped: the process holds no definition", "process", identity.process)
					return false
				}
				ended, held := identity.sweepWith(ctx, definition, &progress)
				unfilled = held
				return ended
			})
		switch outcome {
		case duty.Ran, duty.AlreadyServed:
			retry.Reset()
			progress = backlinkSweepProgress{}
			wait = due.Add(BacklinkSweepPeriod).Sub(c.Now())
		default:
			wait = min(retry.Next(), end.Sub(c.Now()))
		}
		var filled <-chan struct{}
		if unfilled {
			filled = identity.filled
		}
		timer := c.NewTimer(max(wait, 0))
		select {
		case <-ctx.Done():
		case <-timer.C():
		case <-filled:
		}
		timer.Stop()
	}
}

func backlinkSweepPeriodKey(definition string) string {
	return BacklinkSweepLease + "/" + definition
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
	return i.sweepWith(ctx, definition, &backlinkSweepProgress{})
}

func (i *BacklinkIdentity) sweepWith(ctx context.Context, definition BacklinkDefinition, progress *backlinkSweepProgress) (ended, unfilled bool) {
	worker := i.worker(definition)
	swept, err := worker.sweepProgress(ctx, progress)
	switch {
	case err == nil:
		return !swept.ended.IsZero(), false
	case errors.Is(err, errBacklinkUnfilled):
		worker.logger().Info("dispatch: backlink count sweep held: the fill has not ended", "process", worker.Process, "definition", worker.Definition)
		return false, true
	}
	if ctx.Err() == nil {
		if progress.swept.compared == 0 {
			progress.swept = backlinkSwept{}
			progress.remaining = nil
		}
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

type backlinkSweepProgress struct {
	definition string
	boundary   time.Time
	swept      backlinkSwept
	remaining  []string
}

type backlinkPartDifference struct {
	part            string
	stored, counted *int
}

var errBacklinkUnfilled = errors.New("the backlink count definition's fill has not ended")

var errBacklinkSweepUnfinished = errors.New("the backlink sweep's comparison remains unfinished")

func (w *BacklinkWorker) sweep(ctx context.Context) (backlinkSwept, error) {
	return w.sweepProgress(ctx, &backlinkSweepProgress{})
}

func (w *BacklinkWorker) sweepProgress(ctx context.Context, progress *backlinkSweepProgress) (backlinkSwept, error) {
	swept := progress.swept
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
	if swept.started.IsZero() {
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
		progress.remaining = issues
	}
	remaining := progress.remaining
	progress.remaining = remaining[:0]
	for index, issue := range remaining {
		if err := ctx.Err(); err != nil {
			progress.remaining = append(progress.remaining, remaining[index:]...)
			progress.swept = swept
			return swept, err
		}
		compared, parts, differences, err := w.sweepIssue(ctx, issue)
		switch {
		case errors.Is(err, errBacklinkCountCut):
			swept.cut++
			progress.remaining = append(progress.remaining, issue)
			continue
		case errors.Is(err, errBacklinkSweepUnfinished):
			progress.remaining = append(progress.remaining, issue)
			continue
		case err != nil:
			progress.remaining = append(progress.remaining, remaining[index:]...)
			progress.swept = swept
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
	progress.swept = swept
	if len(progress.remaining) > 0 {
		return swept, nil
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
	progress.swept = swept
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
		return false, 0, nil, errBacklinkSweepUnfinished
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
		return false, 0, nil, errBacklinkSweepUnfinished
	case err != nil && w.boundCut(err, issue, began):
		return false, 0, nil, errBacklinkCountCut
	case err != nil:
		return false, 0, nil, err
	}
	if !claimed {
		return false, 0, nil, errBacklinkSweepUnfinished
	}
	if len(differences) == 0 {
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
