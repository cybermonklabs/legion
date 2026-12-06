package refs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The daily sweep of the count kept in the background. A count is kept by the marks its writes
// leave, so a mark lost after its write committed - deleted by hand, or never written by a write
// that fired no trigger and was not repaired (backlink_repair.go) - leaves a stored count that no
// worker counts again. Once a day, under one lease across the processes, the sweep compares every
// stored part of every issue with the count the issue read's statement gives now, the issues with
// the most links first, as the fill takes them, and marks each issue a part of which differs, so
// the mark loop counts it again. It stores nothing itself.
//
// Each issue is compared in one REPEATABLE READ transaction under the issue's claim, the count
// pass's own (claimBacklinkIssue), so no worker stores a count of the issue between the sweep's
// read of the stored parts and its count, and both read one snapshot: the parts stored, and every
// part counted with the statement the worker counts with (BacklinkWorker.parts). A part that
// differs, stored and counted with another number, counted and not stored, or stored and not
// counted, is a lost mark: the sweep marks the issue (backlink_mark_issues, op 'sweep') in that
// transaction and logs each such part, after the commit, as
//
//	msg="dispatch: backlink count differs" definition=<id> issue=<key> part=<part> stored=<n> counted=<n>
//
// with `none` for a part that is not there. An issue it cannot compare is left: one another
// worker's claim holds, which that worker is counting; one whose claim a later commit refused, a
// count newer than the sweep's snapshot; one the definition already owes a count, by its issue mark
// or by a raw mark it has not taken that names the issue, which the mark loop counts again
// whatever differs; one the test hold holds (HoldBacklinkIssues); and, while the fill has not
// ended, one with no stored count, which is the fill's to count.
//
// It records its start and its end in the definition's row: last_sweep_started_at and
// last_sweep_ended_at for every sweep, and first_sweep_started_at and first_sweep_ended_at for the
// first sweep that ended, the start moved by each sweep that starts before any has ended, so the
// first pair is one sweep's. It logs `dispatch: backlink count sweep started` and `dispatch:
// backlink count sweep ended`, the second with the sweep's length.

// BacklinkSweepLease is the lease the sweep runs under (duty.Exclusive), whatever the definition:
// one sweep at a time across the processes, and one in each BacklinkSweepPeriod.
const BacklinkSweepLease = "backlink-count-sweep"

// BacklinkSweepPeriod is how often the sweep runs: once a day.
const BacklinkSweepPeriod = 24 * time.Hour

// backlinkSweepReason is the op of the raw mark the sweep writes of an issue it found to differ.
const backlinkSweepReason = "sweep"

// backlinkSweepRankSQL is every issue the sweep compares in its order: every issue, in the fill's
// order (backlinkIssueLinksSQL, then by key), then every key definition $1 holds a stored part of
// that is no issue now, by key, whose parts the count no longer gives.
const backlinkSweepRankSQL = backlinkIssueLinksSQL + `
	select k.key from (
		select i.key, coalesce(links.n, 0) as n, false as gone from public.issues i
		left join links on links.key = i.key
		union all
		select distinct c.issue_key, 0, true from public.issue_backlink_counts c
		where c.definition_id = $1 and not exists (select 1 from public.issues i where i.key = c.issue_key)
	) k
	order by k.gone, k.n desc, k.key collate "C"`

// RunBacklinkSweep runs the sweep of the definition identity holds until ctx ends, under leases'
// lease BacklinkSweepLease once in each BacklinkSweepPeriod across the processes (duty.RunLeased),
// the first tick at its start: a process whose tick finds the period swept already, by itself or
// by another process, skips it. A tick while the process holds no definition sweeps nothing.
func RunBacklinkSweep(ctx context.Context, identity *BacklinkIdentity, leases duty.Leases) {
	ctx = store.WithTransactionTracking(ctx)
	duty.RunLeasedTo(ctx, identity.log, leases, BacklinkSweepLease, BacklinkSweepPeriod, duty.TickAtStart, identity.sweep)
}

// sweep is one sweep of the definition the process holds, its failure logged.
func (i *BacklinkIdentity) sweep(ctx context.Context) {
	definition, ok := i.Current()
	if !ok {
		i.logger().Info("dispatch: backlink count sweep skipped: the process holds no definition", "process", i.process)
		return
	}
	worker := i.worker(definition)
	if _, err := worker.sweep(ctx); err != nil && ctx.Err() == nil {
		worker.logger().Error("dispatch: backlink count sweep", "process", worker.Process, "definition", worker.Definition, "error", err)
	}
}

// backlinkSwept is what one sweep did: its start and end by the database's clock, how many issues
// it compared, and how many of them it found to differ and marked.
type backlinkSwept struct {
	started, ended   time.Time
	compared, marked int
}

// backlinkPartDifference is one part of an issue whose stored count is not its count: stored or
// counted is nil where that part is not there.
type backlinkPartDifference struct {
	part            string
	stored, counted *int
}

// sweep is one sweep of the worker's definition, from the record of its start to the record of its
// end. It stops, recording no end, at the first issue it fails to compare, at a catalog the
// definition no longer reads as registered over (ErrBacklinkCatalogMoved), and when ctx ends.
func (w *BacklinkWorker) sweep(ctx context.Context) (backlinkSwept, error) {
	var swept backlinkSwept
	switch err := w.Pool.QueryRow(ctx, `
		with now (at) as (select pg_catalog.clock_timestamp())
		update public.backlink_count_definitions d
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
	rows, err := w.Pool.Query(ctx, backlinkSweepRankSQL, w.Definition)
	if err != nil {
		return swept, fmt.Errorf("rank the issues backlink count definition %s sweeps: %w", w.Definition, err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return swept, fmt.Errorf("rank the issues backlink count definition %s sweeps: %w", w.Definition, err)
	}
	for _, issue := range issues {
		if err := ctx.Err(); err != nil {
			return swept, err
		}
		compared, differences, err := w.sweepIssue(ctx, issue)
		if err != nil {
			return swept, err
		}
		if compared {
			swept.compared++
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
		update public.backlink_count_definitions d
		set last_sweep_ended_at = now.at, first_sweep_ended_at = coalesce(d.first_sweep_ended_at, now.at)
		from now where d.id = $1
		returning now.at
	`, w.Definition).Scan(&swept.ended); err != nil {
		return swept, fmt.Errorf("record the end of the sweep of backlink count definition %s: %w", w.Definition, err)
	}
	w.logger().Info("dispatch: backlink count sweep ended", "process", w.Process, "definition", w.Definition,
		"started_at", swept.started, "ended_at", swept.ended, "length", swept.ended.Sub(swept.started),
		"issues", swept.compared, "marked", swept.marked)
	return swept, nil
}

// backlinkPartText is a part's count as the line of a difference writes it, `none` for a part that
// is not there.
func backlinkPartText(count *int) any {
	if count == nil {
		return "none"
	}
	return *count
}

// sweepIssue compares issue's stored parts with its count in one transaction under its claim, and
// marks it where a part differs, which it commits. It answers whether it compared the issue and
// each part that differs, by part; an issue it leaves (the file's comment says which) is not
// compared.
func (w *BacklinkWorker) sweepIssue(ctx context.Context, issue string) (bool, []backlinkPartDifference, error) {
	if backlinkIssueHeld(issue) {
		return false, nil, nil
	}
	if err := w.makeClaim(ctx, issue); err != nil {
		return false, nil, err
	}
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return false, nil, fmt.Errorf("sweep the backlink count of %s: %w", issue, err)
	}
	defer tx.Rollback(context.Background())
	differences, compared, err := w.sweepIn(ctx, tx, issue)
	if err == nil && len(differences) > 0 {
		err = tx.Commit(ctx)
	}
	switch {
	case err != nil && backlinkRetry(err):
		return false, nil, nil
	case err != nil:
		return false, nil, err
	}
	return compared, differences, nil
}

// sweepIn is sweepIssue's transaction, tx, from its claim to its mark of an issue that differs.
func (w *BacklinkWorker) sweepIn(ctx context.Context, tx pgx.Tx, issue string) ([]backlinkPartDifference, bool, error) {
	if claimed, err := claimBacklinkIssue(ctx, tx, issue); err != nil || !claimed {
		return nil, false, err
	}
	if err := w.requireCatalog(ctx, tx, issue); err != nil {
		return nil, false, err
	}
	var owed, filled, exists bool
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from public.backlink_issue_marks where definition_id = $2 and issue_key = $1)
			or exists (select 1 from public.backlink_marks m where $1 = any(m.issues)
				and not exists (select 1 from public.backlink_mark_takes t where t.definition_id = $2 and t.mark_id = m.id)),
			coalesce((select d.fill_ended_at is not null from public.backlink_count_definitions d where d.id = $2), false),
			exists (select 1 from public.issues where key = $1)
	`, issue, w.Definition).Scan(&owed, &filled, &exists); err != nil {
		return nil, false, fmt.Errorf("read what the sweep of %s finds owed: %w", issue, err)
	}
	if owed {
		return nil, false, nil
	}
	rows, err := tx.Query(ctx, `
		select part, count from public.issue_backlink_counts where issue_key = $1 and definition_id = $2
	`, issue, w.Definition)
	if err != nil {
		return nil, false, fmt.Errorf("read the stored backlink counts of %s: %w", issue, err)
	}
	stored := map[string]int{}
	var part string
	var count int
	if _, err := pgx.ForEachRow(rows, []any{&part, &count}, func() error {
		stored[part] = count
		return nil
	}); err != nil {
		return nil, false, fmt.Errorf("read the stored backlink counts of %s: %w", issue, err)
	}
	if len(stored) == 0 && !filled {
		return nil, false, nil
	}
	counted := map[string]int{}
	if exists {
		parts, counts, err := w.parts(ctx, tx, issue)
		if err != nil {
			return nil, false, err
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
		if _, err := tx.Exec(ctx, `select public.backlink_mark_issues(array[$1]::text[], $2)`, issue, backlinkSweepReason); err != nil {
			return nil, false, fmt.Errorf("mark %s, whose backlink count differs: %w", issue, err)
		}
	}
	return differences, true, nil
}
