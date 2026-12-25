package refs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// BacklinkMarksChannel is the channel each mark notifies at its write's commit, which wakes the
// mark loop (RunBacklinkMarks); BacklinkCountsChannel the one each count that stored a changed part
// set notifies at its commit, with {"i": issue, "d": definition, "g": generation}, which the
// socket relay reads (api/backlink_count_relay.go) and which, as a commit that let a claim go, also
// wakes a mark loop whose last pass skipped an issue a claim held, a fill whose last round counted
// nothing and a fill pass that found no free slot (BacklinkIdentity.CountCommitted); and
// BacklinkClaimsChannel the one, with no payload, that a release sends where it notifies no count
// and an issue mark of the issue waits (backlinkReleaseNoticeSQL), which wakes them the same way.
// The release notice is on a channel of its own so the relay is not woken by a count that moved
// nothing.
const (
	BacklinkMarksChannel  = "dispatch_issue_backlink_marks"
	BacklinkCountsChannel = "dispatch_issue_backlink_counts"
	BacklinkClaimsChannel = "dispatch_issue_backlink_claims"
)

const backlinkReleaseNoticeSQL = `select pg_catalog.pg_notify('` + BacklinkClaimsChannel + `', '') where public.issue_backlink_issue_marked($1, $2)`

// BacklinkProbeTick is how often the mark loop checks that no issue mark waits on a wake that never
// came (RunBacklinkMarks): a release whose notice was lost, a claim a transaction that rolled back
// let go, which no notice can follow, or any path whose notice is missing. Each check is one read
// of one entry of an index (backlinkOverdueSQL), whatever the definition owes, and the loop passes
// only when it finds an overdue mark.
const BacklinkProbeTick = 5 * time.Second

const backlinkOverdue = `interval '1 second'`

const backlinkOverdueSQL = `select public.issue_backlink_issue_mark_overdue($1, pg_catalog.clock_timestamp() - ` + backlinkOverdue + `) is not null`

const (
	backlinkRetryFirst = time.Second
	backlinkRetryMax   = time.Minute
)

const (
	backlinkCutRetryFirst = time.Minute
	backlinkCutRetryMax   = time.Hour
)

const (
	backlinkTakeBatch  = 500
	backlinkCountBatch = 500
)

const backlinkMarkDelay = 250 * time.Millisecond

const backlinkRetireAfter = `interval '7 days'`

var backlinkCountBegin = "begin isolation level repeatable read; " + store.StatementTimeoutSetting(backlinkCountStatementTimeout)

var errBacklinkCountCut = errors.New("the backlink count's statement bound ended its count")

type backlinkCut struct {
	retry duty.Backoff
	due   time.Time
}

// ErrBacklinkCatalogMoved is a count pass refused because the catalog no longer reads as the
// definition was registered over: issue_backlink_count_fingerprint_of over the lists of the build
// the definition was made of differs from the definition's catalog_fingerprint, or the definition
// is no longer registered, so a count made now would not be a count of that definition. The pass
// rolls back and leaves its marks.
var ErrBacklinkCatalogMoved = errors.New("the catalog no longer reads as the backlink count definition was registered over")

// BacklinkPool is the part of the Dispatch connection pool the worker uses: statements of its own,
// and the transactions of its passes.
type BacklinkPool interface {
	store.Queryer
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// BacklinkWorker is one process's worker of one count definition.
type BacklinkWorker struct {
	// Pool is the shared pool every statement of the worker runs on.
	Pool BacklinkPool
	// Definition is the id the worker takes marks and stores counts under, registered before its
	// first pass (BacklinkIdentity.Refresh), of this build's definition.
	Definition string
	// Process names the process in the worker's line for each count (docs.Service.ProcessID).
	Process string
	// Logger is where the worker writes its lines; nil is the default logger.
	Logger *slog.Logger

	build *backlinkBuild

	fillWake *backlinkBroadcast

	markDelay time.Duration

	countBatch int

	clock clock.Clock

	cut map[string]*backlinkCut

	at func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error
}

func (w *BacklinkWorker) builtBy() *backlinkBuild {
	if w.build != nil {
		return w.build
	}
	return thisBacklinkBuild()
}

func (w *BacklinkWorker) countBatchSize() int {
	if w.countBatch > 0 {
		return w.countBatch
	}
	return backlinkCountBatch
}

func (w *BacklinkWorker) now() time.Time {
	if w.clock == nil {
		return time.Now()
	}
	return w.clock.Now()
}

// cutAt records that the count's statement bound ended issue's count at now, and answers when its
// retry is due: backlinkCutRetryFirst after its first cut, and twice as long after each cut since
// the worker last counted or forgot it, up to backlinkCutRetryMax.
func (w *BacklinkWorker) cutAt(issue string, now time.Time) time.Time {
	if w.cut == nil {
		w.cut = map[string]*backlinkCut{}
	}
	cut, ok := w.cut[issue]
	if !ok {
		cut = &backlinkCut{retry: duty.Backoff{First: backlinkCutRetryFirst, Max: backlinkCutRetryMax}}
		w.cut[issue] = cut
	}
	cut.due = now.Add(cut.retry.Next())
	return cut.due
}

type backlinkPoint string

const (
	backlinkTakeAfterMarkRead        backlinkPoint = "take-after-mark-read"
	backlinkTakeAfterExpansion       backlinkPoint = "take-after-expansion"
	backlinkTakeAfterCommit          backlinkPoint = "take-after-commit"
	backlinkCountBegun               backlinkPoint = "count-begun"
	backlinkCountAfterClaim          backlinkPoint = "count-after-claim"
	backlinkCountAfterPublicPart     backlinkPoint = "count-after-public-part"
	backlinkCountAfterCount          backlinkPoint = "count-after-count"
	backlinkCountAfterStoreAndDelete backlinkPoint = "count-after-store-and-delete"
	backlinkCountAfterCommit         backlinkPoint = "count-after-commit"
	backlinkCountBeforeNotice        backlinkPoint = "count-before-notice"
	backlinkDistributeBeforeCommit   backlinkPoint = "distribute-before-commit"
	backlinkFillRanked               backlinkPoint = "fill-ranked"
	backlinkFillAfterSlot            backlinkPoint = "fill-after-slot"
	backlinkSweepRanked              backlinkPoint = "sweep-ranked"
	backlinkSweepAfterClaim          backlinkPoint = "sweep-after-claim"
	backlinkSweepBeforeCommit        backlinkPoint = "sweep-before-commit"
)

func (w *BacklinkWorker) reach(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error {
	if w.at == nil {
		return nil
	}
	return w.at(ctx, point, tx, issue)
}

func (w *BacklinkWorker) logger() *slog.Logger {
	if w.Logger != nil {
		return w.Logger
	}
	return slog.Default()
}

// BacklinkPass is what one pass did: how many raw marks it took, and of the issues it listed as
// owed a count, how many it counted and how many it left for a later pass, held by another
// worker's claim or refused by a commit after its snapshot.
type BacklinkPass struct {
	Taken, Counted, Skipped int
	// More says the pass's other issues, those it listed besides the cut issues it holds, filled a
	// batch and it counted some, so more may be owed than it listed.
	More bool
	// Young is how many of the issues it listed it left because their oldest pending mark was
	// younger than the worker's mark delay, and Ripe how long until the first of those issues may
	// be counted: until the oldest of their marks is that old.
	Young int
	Ripe  time.Duration
	// Cut is how many issues it left because the count's statement bound ended their count and
	// their retry is not yet due, and Due when the first of those retries is due: each issue it
	// cut, and, in a pass whose other issues do not fill the batch, each it listed that an earlier
	// pass cut. A pass whose other issues fill the batch looks at no issue an earlier pass cut.
	Cut int
	Due time.Time
	// CutDue says the pass counted or cut one issue whose retry was due and left another that is
	// due, so that it reads the owed issues again before the next.
	CutDue bool
}

func (p *BacklinkPass) leaveCut(due time.Time) {
	if p.Cut == 0 || due.Before(p.Due) {
		p.Due = due
	}
	p.Cut++
}

// RunBacklinkMarks runs the mark loop of identity's definition until ctx ends: under the
// definition the process holds, it passes at once, again at once after a pass that may have left
// more or that left an issue whose retry is due (BacklinkPass.CutDue), and again at each of these:
//
//   - a signal of wake (a pglisten.Hub Wake on BacklinkMarksChannel, which the hub also signals
//     after each LISTEN);
//   - a signal of membership (a pglisten.Hub Wake on processes.MembershipChannel): a process left
//     the registry, and a claim its backend held is let go with no notice, so the loop also wakes
//     the process's fill (RunBacklinkFill), whose last round may have skipped that claim;
//   - the registration of a definition the process did not hold (BacklinkIdentity.Refresh), so it
//     counts under a definition the process comes to hold from then on;
//   - after a pass that skipped an issue another worker's claim or the issue hold held, and only
//     then, the release of a claim (a notice on BacklinkCountsChannel or BacklinkClaimsChannel,
//     BacklinkIdentity.CountCommitted, or the end of a round of this process's fill that counted
//     an issue, RunBacklinkFill) or of the issue hold (ReleaseBacklinkIssues). A pass that finds
//     the issue still claimed waits for the next such release, so the loop passes once for each
//     and never spins;
//   - after a pass that left an issue whose oldest pending mark was younger than
//     backlinkMarkDelay, and only then, the moment the first such issue may be counted, so each
//     issue it left is counted as its own mark reaches backlinkMarkDelay, not when a younger
//     issue's does;
//   - after a pass that left an issue whose count the count's statement bound ended and whose
//     retry is not yet due (BacklinkPass.Cut), and only then, the moment the first such retry is
//     due;
//   - after a pass that failed, which it logs, and only then, a wait that starts at
//     backlinkRetryFirst and doubles with each failure in a row up to backlinkRetryMax;
//   - a signal of probe (a BacklinkProbeTick ticker in a process) at which the definition owes an
//     issue mark older than backlinkOverdue (backlinkOverdueSQL), or at which that read fails; a
//     probe that finds none leaves the loop waiting, and none runs while a failed pass waits for
//     its retry. An issue whose retry is not yet due keeps its marks, so each probe finds one and
//     passes; that pass counts any issue whose mark's notice was lost and leaves the cut issue to
//     its retry.
//
// Its passes leave each issue whose oldest pending mark is younger than backlinkMarkDelay, so an
// issue is counted once its first mark has waited that long, with every write to it since. A pass
// that counted an issue wakes a fill whose last round counted nothing (RunBacklinkFill), as a
// count's release notice does, whether or not the hub's connection is up. A pass refused because
// the catalog moved (ErrBacklinkCatalogMoved) wakes the identity loop (RunBacklinkIdentity).
//
// While the process holds no definition (BacklinkIdentity.Current) it moves, takes, counts and
// probes nothing.
func RunBacklinkMarks(ctx context.Context, identity *BacklinkIdentity, wake, membership <-chan struct{}, probe <-chan time.Time) {
	runBacklinkMarksOn(ctx, clock.Real(), identity, wake, membership, probe)
}

func runBacklinkMarksOn(ctx context.Context, c clock.Clock, identity *BacklinkIdentity, wake, membership <-chan struct{}, probe <-chan time.Time) {
	retry := duty.Backoff{First: backlinkRetryFirst, Max: backlinkRetryMax}
	var worker *BacklinkWorker
	var cutRetry clock.Timer
	defer func() {
		if cutRetry != nil {
			cutRetry.Stop()
		}
	}()
	for {
		identity.marksRegistered.clear()
		identity.released.clear()
		freed := backlinkHoldFreed.wait()
		var released, unheld <-chan struct{}
		var ripe, again, due <-chan time.Time
		var probing <-chan time.Time
		if definition, ok := identity.Current(); ok {
			if worker == nil || worker.Definition != definition.ID {
				worker = identity.worker(definition)
				worker.markDelay, worker.clock = backlinkMarkDelay, c
			}
			pass, err := worker.Pass(ctx)
			if ctx.Err() != nil {
				return
			}
			if pass.Counted > 0 {
				identity.fillCommitted.signal()
			}
			probing = probe
			switch {
			case err != nil:
				worker.logger().Error("dispatch: backlink count pass", "definition", worker.Definition, "error", err)
				identity.catalogMovedBy(err)
				again, probing = time.After(retry.Next()), nil
			case pass.More || pass.CutDue:
				retry.Reset()
				continue
			default:
				retry.Reset()
				if pass.Skipped > 0 {
					released, unheld = identity.released, freed
				}
				if pass.Young > 0 {
					ripe = time.After(pass.Ripe)
				}
				if pass.Cut > 0 {
					cutRetry = c.NewTimerAt(pass.Due)
					due = cutRetry.C()
				}
			}
		}
	wait:
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-membership:
				identity.fillCommitted.signal()
			case <-identity.marksRegistered:
			case <-released:
			case <-unheld:
			case <-ripe:
			case <-again:
			case <-due:
			case <-probing:
				overdue, err := worker.overdue(ctx)
				if ctx.Err() != nil {
					return
				}
				if err == nil && !overdue {
					continue
				}
			}
			break wait
		}
		if cutRetry != nil {
			cutRetry.Stop()
			cutRetry = nil
		}
	}
}

func (w *BacklinkWorker) overdue(ctx context.Context) (bool, error) {
	var overdue bool
	if err := w.Pool.QueryRow(ctx, backlinkOverdueSQL, w.Definition).Scan(&overdue); err != nil {
		return false, fmt.Errorf("probe the issue marks backlink count definition %s owes: %w", w.Definition, err)
	}
	return overdue, nil
}

// Pass moves every committed raw mark out of the inbox into the queue of every registered
// definition, a batch per distribution, then takes every pending raw mark of the worker's own
// definition, a batch per take pass, and then counts each issue the definition owes a count, the
// oldest debt first, up to a batch of them, one count pass each, leaving each whose oldest pending
// issue mark is younger than the worker's mark delay (markDelay). An issue whose count the count's
// statement bound ended (SQLSTATE 57014) keeps its marks, and the pass goes on to the next issue.
// The worker counts that issue again no sooner than its retry is due (cutAt), and only in a pass
// whose other issues do not fill the batch, after them, counting or cutting at most one such issue
// a pass, so that it reads the owed issues again between two of them; it goes on past one whose
// claim another worker holds, or whose mark is young, to the next. Its list of owed issues reads
// one more for each such issue, so none takes the place of another issue. Those waits are the
// worker's own. A count of the issue starts its retries anew, and so does a list that holds every
// issue owed and not that one, which forgets it.
func (w *BacklinkWorker) Pass(ctx context.Context) (BacklinkPass, error) {
	var pass BacklinkPass
	for {
		moved, err := w.distribute(ctx)
		if err != nil {
			return pass, err
		}
		if moved < backlinkTakeBatch {
			break
		}
	}
	for {
		taken, err := w.take(ctx)
		if err != nil {
			return pass, err
		}
		pass.Taken += len(taken)
		if len(taken) < backlinkTakeBatch {
			break
		}
	}
	batch := w.countBatchSize()
	listed := batch + len(w.cut)
	rows, err := w.Pool.Query(ctx, `
		select o.issue_key,
			(select pg_catalog.min(m.marked_at) from public.issue_backlink_issue_marks_of($1, o.issue_key) m),
			pg_catalog.clock_timestamp()
		from public.issue_backlink_issues_owed($1, $2) with ordinality o (issue_key, place) order by o.place
	`, w.Definition, listed)
	if err != nil {
		return pass, fmt.Errorf("list the issues backlink count definition %s owes a count: %w", w.Definition, err)
	}
	type owedIssue struct {
		key         string
		oldest, now time.Time
	}
	issues, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedIssue, error) {
		var issue owedIssue
		err := row.Scan(&issue.key, &issue.oldest, &issue.now)
		return issue, err
	})
	if err != nil {
		return pass, fmt.Errorf("list the issues backlink count definition %s owes a count: %w", w.Definition, err)
	}
	var others, cut []owedIssue
	listedCut := make(map[string]bool, len(w.cut))
	for _, issue := range issues {
		switch {
		case w.cut[issue.key] != nil:
			listedCut[issue.key] = true
			cut = append(cut, issue)
		case len(others) < batch:
			others = append(others, issue)
		}
	}
	if len(issues) < listed {
		maps.DeleteFunc(w.cut, func(key string, _ *backlinkCut) bool { return !listedCut[key] })
	}
	count := func(issue owedIssue) (bool, error) {
		if ripe := issue.oldest.Add(w.markDelay).Sub(issue.now); ripe > 0 {
			if pass.Young == 0 || ripe < pass.Ripe {
				pass.Ripe = ripe
			}
			pass.Young++
			return false, nil
		}
		counted, err := w.count(ctx, issue.key)
		switch {
		case errors.Is(err, errBacklinkCountCut):
			pass.leaveCut(w.cutAt(issue.key, w.now()))
			return true, nil
		case err != nil:
			return false, err
		case counted:
			delete(w.cut, issue.key)
			pass.Counted++
			return true, nil
		}
		pass.Skipped++
		return false, nil
	}
	for _, issue := range others {
		if _, err := count(issue); err != nil {
			return pass, err
		}
	}
	pass.More = len(others) == batch && pass.Counted > 0
	if len(others) == batch {
		return pass, nil
	}
	now := w.now()
	tried := false
	for _, issue := range cut {
		switch due := w.cut[issue.key].due; {
		case due.After(now):
			pass.leaveCut(due)
		case tried:
			pass.CutDue = true
		default:
			spent, err := count(issue)
			if err != nil {
				return pass, err
			}
			tried = spent
		}
	}
	return pass, nil
}

func (w *BacklinkWorker) take(ctx context.Context) ([]int64, error) {
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return nil, fmt.Errorf("take backlink marks: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	rows, err := tx.Query(ctx, `
		select t.mark_id from public.issue_backlink_queue_take($1, $2) t (mark_id) order by t.mark_id
	`, w.Definition, backlinkTakeBatch)
	if err != nil {
		return nil, fmt.Errorf("read the backlink marks to take: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read the backlink marks to take: %w", err)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	if err := w.reach(ctx, backlinkTakeAfterMarkRead, tx, ""); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, backlinkExpansionSQL, w.Definition, ids); err != nil {
		return nil, fmt.Errorf("turn backlink marks into the issue marks of definition %s: %w", w.Definition, err)
	}
	if err := w.reach(ctx, backlinkTakeAfterExpansion, tx, ""); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		delete from public.issue_backlink_mark_queue where definition_id = $1 and mark_id = any($2::bigint[])
	`, w.Definition, ids); err != nil {
		return nil, fmt.Errorf("delete the backlink marks definition %s took: %w", w.Definition, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("take backlink marks: %w", err)
	}
	if err := w.reach(ctx, backlinkTakeAfterCommit, nil, ""); err != nil {
		return nil, err
	}
	return ids, nil
}

const backlinkDistributeSQL = `
	with moved as (
		delete from public.issue_backlink_marks m
		where m.id in (select id from public.issue_backlink_marks order by id limit $1)
		returning m.id, m.at, m.issues, m.nodes
	), queued as (
		insert into public.issue_backlink_mark_queue (definition_id, mark_id, at, issues, nodes)
		select d.id, m.id, m.at, m.issues, m.nodes
		from moved m cross join public.issue_backlink_count_definitions d
		returning 1
	)
	select (select pg_catalog.count(*) from moved)`

func lockBacklinkDefinitions(ctx context.Context, tx pgx.Tx) error {
	return store.ExecLockWait(ctx, tx, `select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-backlink-definitions'), 0)`)
}

func (w *BacklinkWorker) distribute(ctx context.Context) (int, error) {
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, fmt.Errorf("distribute backlink marks: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := lockBacklinkDefinitions(ctx, tx); err != nil {
		return 0, fmt.Errorf("distribute backlink marks: %w", err)
	}
	retired, err := retireBacklinkDefinitions(ctx, tx)
	if err != nil {
		return 0, err
	}
	var moved int
	if err := tx.QueryRow(ctx, backlinkDistributeSQL, backlinkTakeBatch).Scan(&moved); err != nil {
		return 0, fmt.Errorf("distribute backlink marks: %w", err)
	}
	if err := w.reach(ctx, backlinkDistributeBeforeCommit, tx, ""); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("distribute backlink marks: %w", err)
	}
	if len(retired) > 0 {
		w.logger().Info("dispatch: backlink count definitions retired", "process", w.Process, "definitions", strings.Join(retired, ","))
	}
	return moved, nil
}

func retireBacklinkDefinitions(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `
		delete from public.issue_backlink_count_definitions where seen_at < pg_catalog.now() - `+backlinkRetireAfter+` returning id
	`)
	if err != nil {
		return nil, fmt.Errorf("retire the backlink count definitions no process was seen of: %w", err)
	}
	retired, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("retire the backlink count definitions no process was seen of: %w", err)
	}
	if len(retired) == 0 {
		return nil, nil
	}
	for _, table := range []string{"issue_backlink_counts", "issue_backlink_issue_marks"} {
		if _, err := tx.Exec(ctx, `delete from public.`+table+` where definition_id = any($1::text[])`, retired); err != nil {
			return nil, fmt.Errorf("retire the rows of backlink count definitions %s: %w", strings.Join(retired, ","), err)
		}
	}
	return retired, nil
}

func (w *BacklinkWorker) count(ctx context.Context, issue string) (bool, error) {
	if backlinkIssueHeld(issue) {
		return false, nil
	}
	if err := w.makeClaim(ctx, issue); err != nil {
		return false, err
	}
	began := time.Now()
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{BeginQuery: backlinkCountBegin})
	if err != nil {
		return false, fmt.Errorf("count the backlinks of %s: %w", issue, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := w.reach(ctx, backlinkCountBegun, tx, issue); err != nil {
		return false, err
	}
	return w.countAndLog(ctx, tx, issue, began)
}

func (w *BacklinkWorker) countAndLog(ctx context.Context, tx pgx.Tx, issue string, began time.Time) (bool, error) {
	counted, err := w.countIn(ctx, tx, issue)
	switch {
	case err != nil && backlinkRetry(err):
		return false, nil
	case err != nil && w.boundCut(err, issue, began):
		return false, errBacklinkCountCut
	case err != nil || !counted.claimed:
		return false, err
	}
	committedAt := time.Now()
	if !counted.changed {
		if err := w.notifyRelease(ctx, issue); err != nil {
			return true, err
		}
	}
	var oldest any = "none"
	if !counted.oldest.IsZero() {
		oldest = counted.oldest
	}
	line := "dispatch: backlink count stored"
	if !counted.changed {
		line = "dispatch: backlink count unchanged"
	}
	w.logger().Info(line, "process", w.Process, "definition", w.Definition, "issue", issue,
		"generation", counted.generation, "oldest_mark_at", oldest, "claimed_at", counted.claimedAt, "committed_at", committedAt)
	if err := w.reach(ctx, backlinkCountAfterCommit, nil, issue); err != nil {
		return true, err
	}
	return true, nil
}

func (w *BacklinkWorker) boundCut(err error, issue string, began time.Time) bool {
	if !statementTimedOut(err) {
		return false
	}
	w.logger().Warn("dispatch: backlink count cut by its statement bound", "process", w.Process, "definition", w.Definition,
		"issue", issue, "duration", time.Since(began), "bound", backlinkCountStatementTimeout)
	return true
}

// statementTimedOut says whether err ended a statement at its statement_timeout: SQLSTATE 57014,
// which a cancel by request (pg_cancel_backend, or the cancel pgx sends for an ended context) also
// raises, so the message tells the two apart.
func statementTimedOut(err error) bool {
	state := store.ReadSQLState(err)
	return state.Is(pgerrcode.QueryCanceled) && strings.Contains(state.PgError().Message, "statement timeout")
}

func (w *BacklinkWorker) notifyRelease(ctx context.Context, issue string) error {
	if _, err := w.Pool.Exec(ctx, backlinkReleaseNoticeSQL, w.Definition, issue); err != nil {
		return fmt.Errorf("notify the release of the backlink count claim of %s: %w", issue, err)
	}
	return nil
}

func (w *BacklinkWorker) makeClaim(ctx context.Context, issue string) error {
	if _, err := w.Pool.Exec(ctx, `
		insert into public.issue_backlink_count_claims (issue_key)
		select $1 where not exists (select 1 from public.issue_backlink_count_claims where issue_key = $1)
		on conflict do nothing
	`, issue); err != nil {
		return fmt.Errorf("make the backlink count claim of %s: %w", issue, err)
	}
	return nil
}

func claimBacklinkIssue(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	var claimed bool
	switch err := tx.QueryRow(ctx, `
		with held as (select c.issue_key from public.issue_backlink_count_claims c where c.issue_key = $1 for update skip locked)
		update public.issue_backlink_count_claims c set issue_key = held.issue_key from held where c.issue_key = held.issue_key
		returning true
	`, issue).Scan(&claimed); {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("claim the backlink count of %s: %w", issue, err)
	}
	return claimed, nil
}

func (w *BacklinkWorker) requireCatalog(ctx context.Context, tx pgx.Tx, issue string) error {
	build := w.builtBy()
	var current bool
	if err := tx.QueryRow(ctx, `
		select coalesce((select d.catalog_fingerprint = public.issue_backlink_count_fingerprint_of($2, $3, $4)
			from public.issue_backlink_count_definitions d where d.id = $1), false)
	`, w.Definition, build.relations, build.views, build.functions).Scan(&current); err != nil {
		return fmt.Errorf("read the catalog's fingerprint for the backlink count of %s: %w", issue, err)
	}
	if !current {
		return fmt.Errorf("count the backlinks of %s under definition %s: %w", issue, w.Definition, ErrBacklinkCatalogMoved)
	}
	return nil
}

type backlinkCounted struct {
	claimed    bool
	changed    bool
	generation int64
	oldest     time.Time
	claimedAt  time.Time
}

func (w *BacklinkWorker) countIn(ctx context.Context, tx pgx.Tx, issue string) (backlinkCounted, error) {
	var counted backlinkCounted
	claimed, err := claimBacklinkIssue(ctx, tx, issue)
	if err != nil || !claimed {
		return counted, err
	}
	counted.claimed, counted.claimedAt = true, time.Now()
	if err := w.reach(ctx, backlinkCountAfterClaim, tx, issue); err != nil {
		return counted, err
	}
	if err := w.requireCatalog(ctx, tx, issue); err != nil {
		return counted, err
	}
	rows, err := tx.Query(ctx, `
		select m.mark, m.marked_at from public.issue_backlink_issue_marks_of($1, $2) m
	`, w.Definition, issue)
	if err != nil {
		return counted, fmt.Errorf("read the backlink marks of %s: %w", issue, err)
	}
	var marks []int64
	var at time.Time
	var mark int64
	if _, err := pgx.ForEachRow(rows, []any{&mark, &at}, func() error {
		marks = append(marks, mark)
		if counted.oldest.IsZero() || at.Before(counted.oldest) {
			counted.oldest = at
		}
		return nil
	}); err != nil {
		return counted, fmt.Errorf("read the backlink marks of %s: %w", issue, err)
	}
	var exists bool
	var previous int64
	var storedParts []string
	var storedCounts []int
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from public.issues where key = $1),
			coalesce(pg_catalog.max(c.generation), 0),
			pg_catalog.array_agg(c.part order by c.part collate "C"),
			pg_catalog.array_agg(c.count order by c.part collate "C")
		from public.issue_backlink_counts c where c.issue_key = $1 and c.definition_id = $2
	`, issue, w.Definition).Scan(&exists, &previous, &storedParts, &storedCounts); err != nil {
		return counted, fmt.Errorf("read the stored backlink counts of %s: %w", issue, err)
	}
	parts, counts := []string{}, []int{}
	if exists {
		if parts, counts, err = w.parts(ctx, tx, issue); err != nil {
			return counted, err
		}
	}
	if err := w.reach(ctx, backlinkCountAfterCount, tx, issue); err != nil {
		return counted, err
	}
	counted.changed = !sameBacklinkParts(parts, counts, storedParts, storedCounts)
	counted.generation = previous
	if counted.changed {
		counted.generation = previous + 1
		if len(parts) > 0 {
			if _, err := tx.Exec(ctx, `
				insert into public.issue_backlink_counts (issue_key, definition_id, part, count, counted_at, first_counted_at, generation)
				select $1, $2, p.part, p.count, pg_catalog.clock_timestamp(), pg_catalog.clock_timestamp(), $5
				from unnest($3::text[], $4::int[]) with ordinality p (part, count, place)
				order by p.place
				on conflict (issue_key, definition_id, part) do update
				set count = excluded.count, counted_at = excluded.counted_at, generation = excluded.generation
			`, issue, w.Definition, parts, counts, counted.generation); err != nil {
				return counted, fmt.Errorf("store the backlink count of %s: %w", issue, err)
			}
		}
		if _, err := tx.Exec(ctx, `
			delete from public.issue_backlink_counts
			where issue_key = $1 and definition_id = $2 and not (part = any($3::text[]))
		`, issue, w.Definition, parts); err != nil {
			return counted, fmt.Errorf("store the backlink count of %s: %w", issue, err)
		}
	}
	if len(marks) > 0 {
		if _, err := tx.Exec(ctx, `
			delete from public.issue_backlink_issue_marks where definition_id = $1 and issue_key = $2 and mark_id = any($3::bigint[])
		`, w.Definition, issue, marks); err != nil {
			return counted, fmt.Errorf("acknowledge the backlink marks of %s: %w", issue, err)
		}
	}
	if err := w.reach(ctx, backlinkCountBeforeNotice, tx, issue); err != nil {
		return counted, err
	}
	if counted.changed {
		if _, err := tx.Exec(ctx, `
			select pg_catalog.pg_notify($4, pg_catalog.json_build_object('i', $1::text, 'd', $2::text, 'g', $3::bigint)::text)
		`, issue, w.Definition, counted.generation, BacklinkCountsChannel); err != nil {
			return counted, fmt.Errorf("notify the backlink count of %s: %w", issue, err)
		}
	}
	if err := w.reach(ctx, backlinkCountAfterStoreAndDelete, tx, issue); err != nil {
		return counted, err
	}
	hold := armedBacklinkCountHold(issue)
	if hold != nil && !counted.changed {
		if err := lockBacklinkCountParts(ctx, tx, issue, w.Definition); err != nil {
			return counted, fmt.Errorf("lock the backlink count of %s for the claim hold: %w", issue, err)
		}
	}
	if err := waitBacklinkCountHold(ctx, hold); err != nil {
		return counted, err
	}
	if err := tx.Commit(ctx); err != nil {
		return counted, fmt.Errorf("commit the backlink count of %s: %w", issue, err)
	}
	return counted, nil
}

func lockBacklinkCountParts(ctx context.Context, tx pgx.Tx, issue, definition string) error {
	return store.ExecLockWait(ctx, tx, `select 1 from public.issue_backlink_counts where issue_key = $1 and definition_id = $2 for update`, issue, definition)
}

func sameBacklinkParts(parts []string, counts []int, storedParts []string, storedCounts []int) bool {
	if len(parts) != len(storedParts) {
		return false
	}
	for i, part := range parts {
		at, found := slices.BinarySearch(storedParts, part)
		if !found || storedCounts[at] != counts[i] {
			return false
		}
	}
	return true
}

func (w *BacklinkWorker) parts(ctx context.Context, tx pgx.Tx, issue string) ([]string, []int, error) {
	build := w.builtBy()
	rows, err := tx.Query(ctx, backlinkReadersSQL(), issue, build.nodeKinds)
	if err != nil {
		return nil, nil, fmt.Errorf("read the readers of the backlinks of %s: %w", issue, err)
	}
	readers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (backlinkReader, error) {
		var reader backlinkReader
		err := row.Scan(&reader.part, &reader.credential, &reader.base)
		return reader, err
	})
	if err != nil {
		return nil, nil, fmt.Errorf("read the readers of the backlinks of %s: %w", issue, err)
	}
	public, err := backlinkCountAs(ctx, tx, build, issue, nil)
	if err != nil {
		return nil, nil, err
	}
	if err := w.reach(ctx, backlinkCountAfterPublicPart, tx, issue); err != nil {
		return nil, nil, err
	}
	parts, counts := []string{""}, []int{public}
	counted := make(map[string]int, len(readers)+1)
	counted[""] = public
	countAs := func(credential []byte) (int, error) {
		key := string(credential)
		if count, ok := counted[key]; ok {
			return count, nil
		}
		count, err := backlinkCountAs(ctx, tx, build, issue, credential)
		if err == nil {
			counted[key] = count
		}
		return count, err
	}
	for _, reader := range readers {
		base, err := countAs(reader.base)
		if err != nil {
			return nil, nil, err
		}
		count, err := countAs(reader.credential)
		if err != nil {
			return nil, nil, err
		}
		if count != base {
			parts, counts = append(parts, reader.part), append(counts, count-base)
		}
	}
	return parts, counts, nil
}

type backlinkReader struct {
	part             string
	credential, base []byte
}

func backlinkCountAs(ctx context.Context, tx pgx.Tx, build *backlinkBuild, issue string, credential any) (int, error) {
	rows, err := tx.Query(ctx, build.statement, issue, build.nodeKinds, credential)
	if err != nil {
		return 0, fmt.Errorf("count the backlinks of %s: %w", issue, err)
	}
	counts := map[string]int{}
	if err := scanBacklinkCounts(rows, "issue", counts); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	return counts[issue], nil
}

func backlinkRetry(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	switch pgErr.Code {
	case "40001", "40P01", "23505":
		return true
	}
	return false
}

var backlinkExpansionSQL = func() string {
	branches := []string{
		`select r.to_id from public.refs r where r.from_kind = node.kind and r.from_id = node.id and r.to_kind = 'issue'`,
		`select r.to_id from public.refs r where r.from_kind = ` + graphstore.AddressKindSQL("node.kind", "node.id") + ` and r.from_kind <> node.kind and r.from_id = node.id and r.to_kind = 'issue'`,
		`select r.to_id from public.refs r where node.kind = 'artifact-id' and r.from_kind = 'artifact' and r.from_id = node.id and r.to_kind = 'issue'`,
		`select r.to_id from public.artifacts a join public.refs r on r.from_kind = 'artifact' and r.from_id = a.id::text
			where node.kind = 'artifact' and a.ref_key = node.id and r.to_kind = 'issue'`,
		`select a.issue_key from public.artifacts a where node.kind = 'artifact' and a.ref_key = node.id and a.issue_key is not null`,
		`select node.id where node.kind = 'issue'`,
		`select i.parent_key from public.issues i where node.kind = 'issue' and i.key = node.id and i.parent_key is not null`,
		`select l.target_key from public.issue_links l where node.kind = 'issue' and l.issue_key = node.id and l.kind = 'blocked_by'`,
		`select b.to_id from public.block_refs b where node.kind = 'block' and b.from_node = node.id and b.to_kind = 'issue'`,
		`select t.to_id from public.graph_tuples t where t.from_kind = node.kind and t.from_id = node.id and t.to_kind = 'issue'`,
		`select t.to_id from public.graph_tuples t where t.from_kind = ` + graphstore.AddressKindSQL("node.kind", "node.id") + ` and t.from_kind <> node.kind and t.from_id = node.id and t.to_kind = 'issue'`,
	}
	for _, kind := range itemKinds {
		tables, _ := kind.tables()
		block, key := kind.BlockKind(), kind.BlockKind()+"_key"
		branches = append(branches,
			`select r.to_id from public.`+tables.refs+` r where node.kind = '`+block+`' and r.from_node = node.id and r.to_kind = 'issue'`,
			`select r.to_id from public.`+tables.blocks+` b join public.`+tables.refs+` r on r.`+tables.item+` = b.`+tables.item+` and r.block_id = b.block_id
				where node.kind = '`+block+`' and b.node_id = node.id and r.to_kind = 'issue'`,
			`select r.to_id from public.`+tables.refs+` r where node.kind = '`+key+`'
				and r.`+tables.item+` = (case when node.kind = '`+key+`' then pg_catalog.split_part(node.id, '/', 1)::uuid end)
				and r.block_id = pg_catalog.substr(node.id, pg_catalog.strpos(node.id, '/') + 1) and r.to_kind = 'issue'`,
		)
	}
	return `
		with taken as (
			select q.mark_id as id, q.at, q.issues, q.nodes from public.issue_backlink_mark_queue q
			where q.definition_id = $1 and q.mark_id = any($2::bigint[])
		), named (mark_id, at, issue) as (
			select t.id, t.at, i.issue from taken t cross join pg_catalog.unnest(t.issues) i (issue)
			union all
			select t.id, t.at, e.issue
			from taken t
			cross join lateral pg_catalog.jsonb_array_elements(t.nodes) p (pair)
			cross join lateral (select p.pair ->> 0, p.pair ->> 1) node (kind, id)
			cross join lateral (` + strings.Join(branches, "\n\t\t\tunion ") + `) e (issue)
		)
		insert into public.issue_backlink_issue_marks (definition_id, issue_key, mark_id, at)
		select distinct $1::text, n.issue, n.mark_id, n.at from named n where n.issue is not null
		on conflict do nothing`
}()

const (
	backlinkAuthorPart       = "author:"
	backlinkCredentialPart   = "credential:"
	backlinkScopedAuthorPart = "scoped-author:"
)

var backlinkReadersSQL = sync.OnceValue(func() string {
	sources := []string{
		`select r.from_kind, case r.from_kind when 'artifact' then ` + artifactStoreAddress("r.from_id") + ` else r.from_id end
			from public.refs r where r.to_kind = 'issue' and r.to_id = $1 and r.from_kind = any($2)`,
		`select 'block', r.from_node from public.block_refs r where r.to_kind = 'issue' and r.to_id = $1`,
		`select t.from_kind, t.from_id from public.graph_tuples t where t.to_kind = 'issue' and t.to_id = $1`,
	}
	for _, kind := range itemKinds {
		tables, _ := kind.tables()
		sources = append(sources, `select '`+kind.BlockKind()+`', r.from_node from public.`+tables.refs+` r where r.to_kind = 'issue' and r.to_id = $1`)
	}
	sources = append(sources,
		`select 'issue', i.key from public.issues i where i.parent_key = $1`,
		`select 'issue', l.issue_key from public.issue_links l where l.kind = 'blocked_by' and l.target_key = $1`,
		`select 'artifact', a.ref_key from public.artifacts a where a.issue_key = $1`,
	)
	comparesCredential := "false"
	if len(credentialComparedKinds) > 0 {
		comparesCredential = graphstore.AddressKindSQL("n.kind", "n.id") + ` in (` + registrySQL.credentialCompared + `)`
	}
	author, credential := graphstore.AuthorKeySQL("n.made_by"), graphstore.CredentialKeySQL("n.made_by")
	scopedAuthor := `coalesce(` + personScopedAuthorSQL("n") + `, false)`
	return `
		select distinct r.part, r.credential, r.base
		from (` + strings.Join(sources, "\n\t\tunion ") + `) s (kind, id)
		join public.graph_nodes n on n.kind = ` + storedKindSQL("s.kind") + ` and n.id = s.id
		cross join lateral (
			select '` + backlinkAuthorPart + `' || a.author::text, pg_catalog.jsonb_build_object('author', a.author), null::jsonb
			from (select ` + author + `) a (author) where a.author is not null and not (` + comparesCredential + `)
			union all
			select '` + backlinkCredentialPart + `' || c.credential::text, c.credential, null::jsonb
			from (select ` + credential + `) c (credential) where c.credential is not null and (` + comparesCredential + `) and not (` + scopedAuthor + `)
			union all
			select '` + backlinkScopedAuthorPart + `' || a.author::text,
				pg_catalog.jsonb_build_object('author', a.author, 'person_scope', true), pg_catalog.jsonb_build_object('author', a.author)
			from (select ` + author + `) a (author) where a.author is not null and (` + scopedAuthor + `)
		) r (part, credential, base)
		where n.visibility = '` + graphstore.VisibilityAuthor + `'
		order by 1`
})

var backlinkCountHold atomic.Pointer[BacklinkCountHold]

// ErrBacklinkCountHeld is a hold refused because one is armed already.
var ErrBacklinkCountHeld = errors.New("a backlink count is held already")

// BacklinkCountHold is one armed hold of the count of one issue.
type BacklinkCountHold struct {
	issue            string
	standing, freed  chan struct{}
	stood, unblocked sync.Once
}

// HoldBacklinkCount arms the hold of this process's next count of issue: the count stops before
// its commit, until ReleaseBacklinkCount, once it has deleted its marks and either stored a
// changed part set and notified its count, or, where the parts it counted are the ones stored,
// sent no notice of its count and locked the issue's part rows (for update), a lock only a pass a
// hold is armed for takes. Either way it holds the issue's claim row and its part rows, so a
// second connection's `for update nowait` of either fails. Only a test hook calls it.
func HoldBacklinkCount(issue string) (*BacklinkCountHold, error) {
	hold := &BacklinkCountHold{issue: issue, standing: make(chan struct{}), freed: make(chan struct{})}
	if !backlinkCountHold.CompareAndSwap(nil, hold) {
		return nil, ErrBacklinkCountHeld
	}
	return hold, nil
}

// Standing is closed once a count stands at the hold.
func (h *BacklinkCountHold) Standing() <-chan struct{} { return h.standing }

// ReleaseBacklinkCount disarms the hold armed, and the count standing at it goes on to its
// commit. It reports whether a hold was armed.
func ReleaseBacklinkCount() bool {
	hold := backlinkCountHold.Swap(nil)
	if hold == nil {
		return false
	}
	hold.unblocked.Do(func() { close(hold.freed) })
	return true
}

func armedBacklinkCountHold(issue string) *BacklinkCountHold {
	hold := backlinkCountHold.Load()
	if hold == nil || hold.issue != issue {
		return nil
	}
	return hold
}

func waitBacklinkCountHold(ctx context.Context, hold *BacklinkCountHold) error {
	if hold == nil {
		return nil
	}
	hold.stood.Do(func() { close(hold.standing) })
	select {
	case <-hold.freed:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

var backlinkHeldIssues atomic.Pointer[map[string]bool]

var backlinkHoldFreed = newBacklinkBroadcast()

var backlinkHoldChange sync.Mutex

// HoldBacklinkIssues adds keys to this process's issue hold, beside the keys it holds already, until
// ReleaseBacklinkIssues frees them. A key may name no issue yet.
func HoldBacklinkIssues(keys []string) {
	backlinkHoldChange.Lock()
	defer backlinkHoldChange.Unlock()
	held := map[string]bool{}
	if before := backlinkHeldIssues.Load(); before != nil {
		maps.Copy(held, *before)
	}
	for _, key := range keys {
		held[key] = true
	}
	storeBacklinkHold(held)
}

// ReleaseBacklinkIssues frees keys from this process's issue hold, or every key where it names
// none, and wakes the process's mark loop and fill (backlinkHoldFreed), which count the issues
// freed at once. It reports whether the hold held any key it freed.
func ReleaseBacklinkIssues(keys ...string) bool {
	backlinkHoldChange.Lock()
	defer backlinkHoldChange.Unlock()
	before := backlinkHeldIssues.Load()
	if before == nil {
		return false
	}
	if len(keys) == 0 {
		backlinkHeldIssues.Store(nil)
		backlinkHoldFreed.signal()
		return true
	}
	held := maps.Clone(*before)
	freed := false
	for _, key := range keys {
		freed = freed || held[key]
		delete(held, key)
	}
	storeBacklinkHold(held)
	if freed {
		backlinkHoldFreed.signal()
	}
	return freed
}

func storeBacklinkHold(held map[string]bool) {
	if len(held) == 0 {
		backlinkHeldIssues.Store(nil)
		return
	}
	backlinkHeldIssues.Store(&held)
}

func backlinkIssueHeld(issue string) bool {
	held := backlinkHeldIssues.Load()
	return held != nil && (*held)[issue]
}
