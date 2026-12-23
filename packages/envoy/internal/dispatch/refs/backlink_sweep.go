package refs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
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
// counted, is a lost mark: the sweep marks the issue (issue_backlink_mark_issues, op 'sweep') in
// that transaction and logs each such part, after the commit, as
//
//	msg="dispatch: backlink count differs" definition=<id> issue=<key> part=<part> stored=<n> counted=<n>
//
// with `none` for a part that is not there. An issue it cannot compare is left: one another
// worker's claim holds, which that worker is counting; one whose claim a later commit refused, a
// count newer than the sweep's snapshot; one the definition already owes a count, by its issue mark
// or by a raw mark it has not taken that names the issue, in the shared inbox or in its own queue
// and never another definition's (issue_backlink_owes_issue, a function of migration 20261222200000
// that sets enable_seqscan = off for its call alone, reads the definition's own), which the mark
// loop counts again whatever differs; and one the test hold holds (HoldBacklinkIssues). A
// comparison that marks its issue commits, and the mark notifies the mark loops; any other rolls
// back, and then notifies its claim's release where an issue mark of the issue waits
// (backlinkReleaseNoticeSQL), so a mark loop whose pass skipped the issue while the sweep held it
// passes again at once, and a day's sweep of every issue sends no notice where none waits.
//
// The sweep starts only once the definition's fill has ended: until then the fill's own rank and
// counts run beside the reads, a sweep beside them would rank every issue a second time, and it
// could compare only the issues the fill had stored. An attempt before the fill's end records no
// start, ranks nothing, logs `dispatch: backlink count sweep held: the fill has not ended` and
// does not serve the day, and the fill's end wakes the sweep loop (RunBacklinkFill), so the day's
// sweep starts then and not at the loop's next retry.
//
// It records its start and its end in the definition's row: last_sweep_started_at and
// last_sweep_ended_at for every sweep, and first_sweep_started_at and first_sweep_ended_at for the
// first sweep that ended, the start moved by each sweep that starts before any has ended, so the
// first pair is one sweep's. It logs `dispatch: backlink count sweep started` and `dispatch:
// backlink count sweep ended`, the second with the sweep's length, the issues it compared, the
// parts it compared, stored or counted, and the issues it marked.
//
// A sweep that stops - at an issue it fails to compare, at a catalog that moved, or in a process
// that holds no definition yet - does not serve the day: the lease's record of the day in
// duty_passes is written only for a sweep that ended, and RunBacklinkSweep tries again each
// backlinkSweepRetry until one does, so a lost mark waits for the next try of the same day and not
// for the next day. Each try compares every issue from the start, and a sweep that stopped records
// no end.

// BacklinkSweepLease is the lease the sweep runs under (duty.ExclusiveAttempt), whatever the
// definition: one sweep at a time across the processes, and one in each BacklinkSweepPeriod.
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

// backlinkSweepRetry is how long RunBacklinkSweep waits before it tries again inside a period it
// has not served: after a sweep that stopped or a process that held no definition, and after an
// attempt another process's lease or an unreadable lease or record refused. Each further attempt
// in a row waits twice as long as the one before, up to backlinkSweepRetryMax, so a fault that
// does not clear is not a full comparison of every issue each minute of the day.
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
// backlinkSweepRetry where that comes first.
func RunBacklinkSweep(ctx context.Context, identity *BacklinkIdentity, leases duty.Leases) {
	runBacklinkSweepOn(ctx, clock.Real(), identity, leases)
}

// runBacklinkSweepOn is RunBacklinkSweep with its waits on c, so a check drives the loop on a fake
// clock. The lease's own statements keep their bound on the wall clock (duty.ExclusiveAttempt).
//
// A period served, by this attempt or another process's, is waited out from the moment the attempt
// began: the next attempt is one period later, so it falls in the next period, as a ticker of that
// period would deliver it. Any other attempt is repeated after the wait of its place in a row of
// them (backlinkSweepRetry, then twice as long each time, up to backlinkSweepRetryMax), or at the
// end of the period the attempt fell in when that is sooner, so the first attempt of the next
// period is not late.
func runBacklinkSweepOn(ctx context.Context, c clock.Clock, identity *BacklinkIdentity, leases duty.Leases) {
	ctx = poolguard.WithTransactionTracking(ctx)
	retry := duty.Backoff{First: backlinkSweepRetry, Max: backlinkSweepRetryMax}
	for ctx.Err() == nil {
		// A fill's end before this point is one the attempt below reads.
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
		// The fill's end, which the loop waits for only after an attempt the unended fill held.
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

// sweep is one attempt at the sweep of the definition the process holds: whether the sweep ended,
// which is what serves the period (duty.ExclusiveAttempt), and whether the definition's unended
// fill held it (errBacklinkUnfilled). A sweep that stopped is logged and answers false, so the
// period stays unserved and the next attempt sweeps again from the first issue, the ones before
// the failure and the ones after it.
//
// A process that holds no definition registers one first (Refresh), as its identity loop would,
// so a process whose registration at boot failed and has not been tried again yet, or that runs
// while the catalog could not be verified, answers false rather than serving the period with no
// sweep. A sweep that stopped at a catalog that moved (ErrBacklinkCatalogMoved) registers the
// definition over the new catalog before it answers, so the next attempt sweeps that one.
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

// refreshForSweep is Refresh with its failure logged, for a sweep that needs the definition the
// catalog now calls for.
func (i *BacklinkIdentity) refreshForSweep(ctx context.Context) {
	if err := i.Refresh(ctx); err != nil && ctx.Err() == nil {
		i.logger().Error("dispatch: backlink count sweep: refresh the process's definition", "process", i.process, "error", err)
	}
}

// backlinkSwept is what one sweep did: its start and end by the database's clock, how many issues
// it compared, how many parts of them, each stored or counted, and how many issues it found to
// differ and marked.
type backlinkSwept struct {
	started, ended          time.Time
	compared, parts, marked int
}

// backlinkPartDifference is one part of an issue whose stored count is not its count: stored or
// counted is nil where that part is not there.
type backlinkPartDifference struct {
	part            string
	stored, counted *int
}

// errBacklinkUnfilled is a sweep that did not start because its definition's fill has not ended.
var errBacklinkUnfilled = errors.New("the backlink count definition's fill has not ended")

// sweep is one sweep of the worker's definition, from the record of its start to the record of its
// end. It does not start, records nothing and ranks nothing, while the definition's fill has not
// ended (errBacklinkUnfilled). It stops, recording no end, at the first issue it fails to compare,
// at a catalog the definition no longer reads as registered over (ErrBacklinkCatalogMoved), and
// when ctx ends; the issues after the one it stopped at are not compared, and the next sweep
// compares them all.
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
		if err != nil {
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
		"issues", swept.compared, "parts", swept.parts, "marked", swept.marked)
	return swept, nil
}

// sweepRank reads the issues the sweep compares, in its order (backlinkSweepRankSQL), with a serial
// plan (backlinkSerialSQL), and reaches backlinkSweepRanked in that transaction once it has read
// them.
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

// backlinkPartText is a part's count as the line of a difference writes it, `none` for a part that
// is not there.
func backlinkPartText(count *int) any {
	if count == nil {
		return "none"
	}
	return *count
}

// sweepIssue compares issue's stored parts with its count in one transaction under its claim, and
// marks it where a part differs, which it commits, the mark notifying the mark loops at the
// commit. Otherwise it rolls back, and then notifies its claim's release where an issue mark of the
// issue waits (notifyRelease), for a mark loop that skipped the issue while the sweep held it. It
// answers whether it compared the issue, how many parts it compared, each stored or counted, and
// each part that differs, by part; an issue it leaves (the file's comment says which) is not
// compared.
func (w *BacklinkWorker) sweepIssue(ctx context.Context, issue string) (bool, int, []backlinkPartDifference, error) {
	if backlinkIssueHeld(issue) {
		return false, 0, nil, nil
	}
	if err := w.makeClaim(ctx, issue); err != nil {
		return false, 0, nil, err
	}
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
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

// sweepIn is sweepIssue's transaction, tx, from its claim to its mark of an issue that differs. It
// answers each part that differs, how many parts it compared, whether it compared the issue and
// whether it claimed it.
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

// backlinkCountOwedSQL answers whether definition $1 owes issue $2 a count by an issue mark or a
// raw mark of its own queue that names the issue (issue_backlink_owes_issue), or owes any count at
// all: a raw mark in the shared inbox, or a row of the definition's queue, whatever either names. A
// raw mark names the nodes a write touched beside the issues it named, and the take pass alone
// turns a node into the issues it links into, so a mark that names the issue through a node is
// among these and no read of the issue's key finds it.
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
