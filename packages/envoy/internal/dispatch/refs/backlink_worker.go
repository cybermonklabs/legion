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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The worker of the issue's backlink count kept in the background. Each write of what the count
// reads leaves a raw mark in its own transaction (backlink_marks.go); a worker in each process
// turns the marks into debts of its own definition, counts each issue it owes again with the
// statement the issue read counts with (backlinkCountSQL), and stores the counts, so a read can
// answer a stored count where it would otherwise count. It works in three passes, each its own
// transaction:
//
//   - the distribution moves the committed raw marks out of the inbox, issue_backlink_marks, into
//     the queue of every registered definition, issue_backlink_mark_queue, in one statement under
//     the lock registration takes (backlinkDefinitionsLock), so a definition registered later needs
//     none of them: its fill counts after them. A mark is pending while its row is there, and no id
//     is compared with another, so a write whose mark has a lower id and commits later stays in
//     the inbox until the next distribution moves it;
//   - the take pass reads the definition's own pending rows of the queue, turns each into issue
//     marks of the definition - a node a mark names into a mark of each issue the node's links
//     reach, read in the take's own snapshot, which holds the mark's write - and deletes those
//     rows, all at one commit, so a worker that stops before it leaves every row to the next one,
//     and one that stops after it leaves each debt as an issue mark. It reads no other
//     definition's rows, whatever statistics ANALYZE last took and whichever plan a statement
//     runs under: each read of the definition's own rows of the queue and of its issue marks, in
//     this file, the report and the sweep, is a function of migration 20261222200000 that sets
//     enable_seqscan = off for its call alone, so it reads them through an index whose first
//     column is definition_id.
//     So a definition retained with no worker (backlinkRetireAfter) costs a live definition's
//     take nothing;
//   - the count pass, for one issue, claims the issue's row of issue_backlink_count_claims, which
//     every definition shares, so no two workers count one issue at once; checks the catalog still
//     reads as the definition was registered over; reads the definition's issue marks of the
//     issue and the part set it stores of it; counts every part of the issue in one REPEATABLE
//     READ snapshot, the first part for a reader who is the author of no node and one for each
//     reader the issue's links tell apart (backlinkReadersSQL): each author of a node reserved for
//     its author, and each credential of an interaction, reserved for the credential that asked
//     it, that links into it; where the parts differ from the ones stored, stores them and
//     notifies; and deletes exactly the issue marks it read, all at one commit. A pass whose parts
//     are the ones stored, each with its count, writes no part row and sends no notice (countIn
//     says why), and after its commit notifies its claim's release where an issue mark of the
//     issue waits (backlinkReleaseNoticeSQL). Another connection sees none of it before that
//     commit and all of it after, and a stop before it leaves every issue mark it read.
//
// A count never replaces a count of a later snapshot: the claim is made by an update of the
// claim row, so a pass whose snapshot is older than another pass's commit is refused at the
// claim (40001), rolls back, acknowledges nothing and leaves its marks for a later pass.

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

// backlinkReleaseNoticeSQL notifies BacklinkClaimsChannel where definition $1 owes issue $2 an
// issue mark (issue_backlink_issue_marked, migration 20261222200000, one read through the primary
// key), in a statement of its own once a transaction that held the issue's claim and notified no
// count has committed or rolled back. A worker whose pass skipped the issue took its mark before
// it tried the claim, so before the release, and the read, after it, sees the mark; the releasing
// transaction's own snapshot, older than that mark, could not. Where no mark waits, no loop waits
// on the claim, and it sends nothing. A release that rolled back by a fault, or whose process
// stopped before the statement, sends nothing either (BacklinkProbeTick).
const backlinkReleaseNoticeSQL = `select pg_catalog.pg_notify('` + BacklinkClaimsChannel + `', '') where public.issue_backlink_issue_marked($1, $2)`

// BacklinkProbeTick is how often the mark loop checks that no issue mark waits on a wake that never
// came (RunBacklinkMarks): a release whose notice was lost, a claim a transaction that rolled back
// let go, which no notice can follow, or any path whose notice is missing. Each check is one read
// of one entry of an index (backlinkOverdueSQL), whatever the definition owes, and the loop passes
// only when it finds an overdue mark.
const BacklinkProbeTick = 5 * time.Second

// backlinkOverdue is how old an issue mark is when the probe takes it for one no wake reached: the
// second a stored count may trail a write by, four times the delay (backlinkMarkDelay) after which
// the loop counts an issue's oldest mark. A count that holds a claim longer than that has its
// issue's marks taken for overdue too, which costs one pass per probe that finds the issue still
// claimed.
const backlinkOverdue = `interval '1 second'`

// backlinkOverdueSQL is the probe: whether definition $1 owes an issue mark older than
// backlinkOverdue, by the database's clock, which stamped the marks. issue_backlink_issue_mark_overdue
// (migration 20261222200000) reads the oldest such mark through the index of the issue marks by
// definition and at, with a limit of one and enable_seqscan off for its call alone.
const backlinkOverdueSQL = `select public.issue_backlink_issue_mark_overdue($1, pg_catalog.clock_timestamp() - ` + backlinkOverdue + `) is not null`

// backlinkRetryFirst and backlinkRetryMax bound how long a backlink loop waits before it tries a
// failed pass, refresh or round again (duty.Backoff): a second at first, each further try in a row
// twice the wait before it, up to a minute, so a fault that does not clear costs one try a minute.
const (
	backlinkRetryFirst = time.Second
	backlinkRetryMax   = time.Minute
)

// backlinkTakeBatch is how many raw marks one distribution moves and one take pass takes at most,
// and backlinkCountBatch how many owed issues one pass lists to count, the oldest debts first.
const (
	backlinkTakeBatch  = 500
	backlinkCountBatch = 500
)

// backlinkMarkDelay is how long the mark loop leaves an issue after its oldest pending mark before
// it counts it (RunBacklinkMarks). A writer's page reads the issue again as soon as its write
// answers, and a count of the issue beside those reads is one more run of the count statement they
// run: a page's reads after a comment end within about 140 ms of it, so the loop counts after them,
// with margin, and a burst of writes to one issue inside the delay is counted once. The delay is a
// quarter of the second a stored count may trail a write by.
const backlinkMarkDelay = 250 * time.Millisecond

// backlinkDefinitionsLock is the transaction advisory lock registration and distribution share,
// each as its transaction's first statement: a definition registered after a distribution needs
// none of the raw marks that distribution moved, whose writes committed before its registration
// and so before its fill's snapshots, and a distribution after a registration moves each raw mark
// into the new definition's queue too.
const backlinkDefinitionsLock = `select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-backlink-definitions'), 0)`

// backlinkRetireAfter is how long a definition stays registered with no process of it seen
// (seen_at): a distribution then retires it with its rows. A live process refreshes seen_at
// whatever its worker does, so a quiet or stopped worker never retires its definition; a process
// of a retired definition that starts again registers it again and fills it. Until then its
// queue keeps every raw mark distributed since it stopped, so a process of it that returns within
// that time counts them; a live definition's passes read none of them.
const backlinkRetireAfter = `interval '7 days'`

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

	// build is what Definition was made of, the statement the worker counts with and the lists it
	// reads the catalog's fingerprint over; nil is this build's (thisBacklinkBuild). Only a check
	// sets another, for a definition of another build over the same database.
	build *backlinkBuild

	// fillWake is the fill's wake of the worker's process (BacklinkIdentity.CountCommitted), which
	// a fill pass that found no free slot waits for beside its back-off; nil, as in a worker no
	// identity made, is no wake, and such a pass waits out its back-off.
	fillWake *backlinkBroadcast

	// markDelay is how long Pass leaves an issue after its oldest pending issue mark before it
	// counts it: backlinkMarkDelay in the mark loop's own worker (RunBacklinkMarks), and none in a
	// worker a caller makes, whose Pass counts every issue it lists.
	markDelay time.Duration

	// at, set only by a test, is told of each point a pass reaches, with the pass's transaction
	// where one is open there and the issue of a count; an error it answers stops the pass there as
	// a crash would, its transaction rolled back.
	at func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error
}

// builtBy is the build the worker's definition was made of.
func (w *BacklinkWorker) builtBy() *backlinkBuild {
	if w.build != nil {
		return w.build
	}
	return thisBacklinkBuild()
}

// backlinkPoint is a point of a pass a test stops or holds the worker at.
type backlinkPoint string

const (
	backlinkTakeAfterMarkRead  backlinkPoint = "take-after-mark-read"
	backlinkTakeAfterExpansion backlinkPoint = "take-after-expansion"
	backlinkTakeAfterCommit    backlinkPoint = "take-after-commit"
	// backlinkCountBegun is a mark loop's count pass's, after the claim row is made and before its
	// transaction's first statement, the claim, which takes its snapshot. A fill pass, whose first
	// statement is its slot, reaches backlinkFillAfterSlot instead.
	backlinkCountBegun               backlinkPoint = "count-begun"
	backlinkCountAfterClaim          backlinkPoint = "count-after-claim"
	backlinkCountAfterPublicPart     backlinkPoint = "count-after-public-part"
	backlinkCountAfterCount          backlinkPoint = "count-after-count"
	backlinkCountAfterStoreAndDelete backlinkPoint = "count-after-store-and-delete"
	backlinkCountAfterCommit         backlinkPoint = "count-after-commit"
	// backlinkCountBeforeNotice is a count pass's, once it has stored a changed part set and
	// deleted the marks it read, just before the notice of a changed part set (countIn's step h),
	// as backlinkCountAfterStoreAndDelete is just after it.
	backlinkCountBeforeNotice backlinkPoint = "count-before-notice"
	// backlinkDistributeBeforeCommit is a distribution's, after it retired the definitions no
	// process was seen of and moved the raw marks into every registered definition's queue,
	// before its commit, with the lock registration takes held.
	backlinkDistributeBeforeCommit backlinkPoint = "distribute-before-commit"
	// backlinkFillRanked is the fill's, once it has read the issues it counts, in their order.
	backlinkFillRanked backlinkPoint = "fill-ranked"
	// backlinkFillAfterSlot is a fill pass's, after the slot statement, the first of its count
	// transaction, or for an issue it counts alone once it holds every slot, and before its claim of
	// the issue it took.
	backlinkFillAfterSlot backlinkPoint = "fill-after-slot"
	// backlinkSweepRanked is the sweep's, once it has read the issues it compares, in their order.
	backlinkSweepRanked backlinkPoint = "sweep-ranked"
	// backlinkSweepAfterClaim is a sweep's comparison of an issue, once its claim of the issue holds
	// and before it reads what the definition owes the issue.
	backlinkSweepAfterClaim backlinkPoint = "sweep-after-claim"
	// backlinkSweepBeforeCommit is a sweep's comparison of an issue a part of which differs, once it
	// has marked the issue and before its commit.
	backlinkSweepBeforeCommit backlinkPoint = "sweep-before-commit"
)

// reach tells the test's hook, if one is set, that the pass stands at point.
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
	// More says the pass listed a whole batch of owed issues and counted some, so more may be
	// owed than it listed.
	More bool
	// Young is how many of the issues it listed it left because their oldest pending mark was
	// younger than the worker's mark delay, and Ripe how long until the first of those issues may
	// be counted: until the oldest of their marks is that old.
	Young int
	Ripe  time.Duration
}

// RunBacklinkMarks runs the mark loop of identity's definition until ctx ends: under the
// definition the process holds, it passes at once, again at once after a pass that may have left
// more, and again at each of these:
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
//   - after a pass that failed, which it logs, and only then, a wait that starts at
//     backlinkRetryFirst and doubles with each failure in a row up to backlinkRetryMax;
//   - a signal of probe (a BacklinkProbeTick ticker in a process) at which the definition owes an
//     issue mark older than backlinkOverdue (backlinkOverdueSQL), or at which that read fails; a
//     probe that finds none leaves the loop waiting, and none runs while a failed pass waits for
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
	retry := duty.Backoff{First: backlinkRetryFirst, Max: backlinkRetryMax}
	var worker *BacklinkWorker
	for {
		// A registration, a release or a release of the issue hold before this point is one the
		// reads below see.
		identity.marksRegistered.clear()
		identity.released.clear()
		freed := backlinkHoldFreed.wait()
		// The releases the loop waits for: none, unless its pass skipped a claimed or held issue.
		var released, unheld <-chan struct{}
		// The moment the youngest mark its pass left is old enough, and the retry of a pass that
		// failed: none, unless its pass left one or failed.
		var ripe, again <-chan time.Time
		// The probe's tick: none while the process holds no definition or a retry waits.
		var probing <-chan time.Time
		if definition, ok := identity.Current(); ok {
			if worker == nil || worker.Definition != definition.ID {
				worker = identity.worker(definition)
				worker.markDelay = backlinkMarkDelay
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
			case pass.More:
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
	}
}

// overdue is the mark loop's probe (backlinkOverdueSQL): whether the worker's definition owes an
// issue mark older than backlinkOverdue.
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
// issue mark is younger than the worker's mark delay (markDelay).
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
	// The function answers the issues in their order, which with ordinality keeps. The oldest mark
	// of each, and the moment it is compared with, are read on one clock, the database's, which
	// stamped the marks; that moment is read after the statement's snapshot, so no mark the
	// statement sees is younger than it.
	rows, err := w.Pool.Query(ctx, `
		select o.issue_key,
			(select pg_catalog.min(m.marked_at) from public.issue_backlink_issue_marks_of($1, o.issue_key) m),
			pg_catalog.clock_timestamp()
		from public.issue_backlink_issues_owed($1, $2) with ordinality o (issue_key, place) order by o.place
	`, w.Definition, backlinkCountBatch)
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
	for _, issue := range issues {
		if ripe := issue.oldest.Add(w.markDelay).Sub(issue.now); ripe > 0 {
			if pass.Young == 0 || ripe < pass.Ripe {
				pass.Ripe = ripe
			}
			pass.Young++
			continue
		}
		counted, err := w.count(ctx, issue.key)
		if err != nil {
			return pass, err
		}
		if counted {
			pass.Counted++
		} else {
			pass.Skipped++
		}
	}
	pass.More = len(issues) == backlinkCountBatch && pass.Counted > 0
	return pass, nil
}

// take is one take pass: at most backlinkTakeBatch of the definition's own pending raw marks,
// the lowest ids first, each row locked so no other worker of the definition takes it in the same
// moment, turned into the definition's issue marks in the same snapshot, and deleted from the
// definition's queue, at one commit. It reads no other definition's rows: issue_backlink_queue_take
// (migration 20261222200000) reads and locks the rows, the limit and the lock inside its call. A
// row a distribution committed is in the take's snapshot only after that distribution read the
// mark, so the mark's write is in the snapshot the expansion reads. It answers the ids it took,
// none when another worker's commit refused it (the rows are that worker's, or taken again by a
// later pass).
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
		return takeRefused(fmt.Errorf("read the backlink marks to take: %w", err))
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return takeRefused(fmt.Errorf("read the backlink marks to take: %w", err))
	}
	if len(ids) == 0 {
		return nil, nil
	}
	if err := w.reach(ctx, backlinkTakeAfterMarkRead, tx, ""); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, backlinkExpansionSQL, w.Definition, ids); err != nil {
		return takeRefused(fmt.Errorf("turn backlink marks into the issue marks of definition %s: %w", w.Definition, err))
	}
	if err := w.reach(ctx, backlinkTakeAfterExpansion, tx, ""); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		delete from public.issue_backlink_mark_queue where definition_id = $1 and mark_id = any($2::bigint[])
	`, w.Definition, ids); err != nil {
		return takeRefused(fmt.Errorf("delete the backlink marks definition %s took: %w", w.Definition, err))
	}
	if err := tx.Commit(ctx); err != nil {
		return takeRefused(fmt.Errorf("take backlink marks: %w", err))
	}
	if err := w.reach(ctx, backlinkTakeAfterCommit, nil, ""); err != nil {
		return nil, err
	}
	return ids, nil
}

// backlinkDistributeSQL moves at most $1 committed raw marks, the lowest ids first, out of the
// inbox into the queue of every registered definition, unexpanded, and answers how many it moved.
// The delete and the insert are one statement, so a mark is in the inbox or in every queue, never
// in both and never in neither; a mark moved while no definition is registered is deleted, since a
// definition registered later fills after it. In READ COMMITTED the statement's snapshot is taken
// after the lock it runs under is granted, so it reads every definition whose registration
// committed before.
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

// distribute is one distribution, in a READ COMMITTED transaction of its own whose first
// statement takes the lock registration takes (backlinkDefinitionsLock): it retires each
// definition no process was seen of for backlinkRetireAfter (retireBacklinkDefinitions), then
// moves at most backlinkTakeBatch raw marks into the queue of every definition left registered
// (backlinkDistributeSQL), at one commit. A stop before the commit leaves every raw mark in the
// inbox and no queue row of it. It answers how many raw marks it moved.
func (w *BacklinkWorker) distribute(ctx context.Context) (int, error) {
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, fmt.Errorf("distribute backlink marks: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, backlinkDefinitionsLock); err != nil {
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

// retireBacklinkDefinitions retires, in tx, which holds the lock registration takes, each
// definition no process was seen of (seen_at) for backlinkRetireAfter, with its rows: its row of
// issue_backlink_count_definitions, and with it its queue rows and its report rows (on delete
// cascade), its stored counts and its issue marks. It answers the ids it retired.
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

// count is one count pass of issue, the mark loop's: it makes the issue's claim row where none
// exists, and runs the pass's transaction from its claim to its commit, which logs its line
// (countAndLog). It answers whether it counted the issue and acknowledged its marks, a count
// that found the part set stored and so stored nothing included: false for an issue another
// worker's claim holds or whose claim a later commit refused, and for an issue the test hold
// keeps from being counted (HoldBacklinkIssues), each of which keeps its marks.
func (w *BacklinkWorker) count(ctx context.Context, issue string) (bool, error) {
	if backlinkIssueHeld(issue) {
		return false, nil
	}
	if err := w.makeClaim(ctx, issue); err != nil {
		return false, err
	}
	tx, err := w.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return false, fmt.Errorf("count the backlinks of %s: %w", issue, err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := w.reach(ctx, backlinkCountBegun, tx, issue); err != nil {
		return false, err
	}
	return w.countAndLog(ctx, tx, issue)
}

// countAndLog runs the count pass's transaction tx, a mark loop's or a fill pass's, from its claim
// to its commit (countIn), and answers as count does. A count that stored no changed part set, and
// so notified no count, then notifies its claim's release where an issue mark of the issue waits
// (notifyRelease). It logs `dispatch: backlink count stored` for a count that stored a changed part
// set, and `dispatch: backlink count unchanged`, with the same fields and the generation still
// stored, for one that did not.
func (w *BacklinkWorker) countAndLog(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	counted, err := w.countIn(ctx, tx, issue)
	switch {
	case err != nil && backlinkRetry(err):
		return false, nil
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

// notifyRelease runs backlinkReleaseNoticeSQL for issue, once a transaction of the worker that held
// the issue's claim, and notified no count, has let it go.
func (w *BacklinkWorker) notifyRelease(ctx context.Context, issue string) error {
	if _, err := w.Pool.Exec(ctx, backlinkReleaseNoticeSQL, w.Definition, issue); err != nil {
		return fmt.Errorf("notify the release of the backlink count claim of %s: %w", issue, err)
	}
	return nil
}

// makeClaim makes issue's claim row where none exists, in a statement of its own, so the
// transaction that claims it (claimBacklinkIssue) finds it whichever worker made it first. A mark
// never touches it. The insert is made only where the row's committed version is not there: an
// insert on conflict alone waits on a row another worker's open claim has updated, so a second
// worker would wait for the first's count rather than skip it.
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

// claimBacklinkIssue claims issue in tx, a REPEATABLE READ transaction whose snapshot its first
// statement takes: this claim, in a pass of the mark loop or the sweep, or the slot
// (backlinkFillSlotSQL), in a fill pass. The claim is the issue's claim row, skipped where another
// worker holds it, and updated, so a pass whose snapshot was taken before another pass's commit is
// refused here (40001). It answers false for a claim another worker holds.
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

// requireCatalog fails, wrapping ErrBacklinkCatalogMoved, unless the catalog reads in tx as the
// worker's definition was registered over: issue_backlink_count_fingerprint_of over the lists of
// the build the definition was made of is the definition's catalog fingerprint.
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

// backlinkCounted is what one count pass did: whether it claimed the issue, whether the parts it
// counted differ from the ones stored (changed), and the generation the issue's parts carry at its
// commit, the next one where it stored them and the one still stored where it did not.
type backlinkCounted struct {
	claimed    bool
	changed    bool
	generation int64
	oldest     time.Time
	claimedAt  time.Time
}

// countIn is the count pass's transaction, tx, from its claim to its commit, its steps marked (a)
// to (i) in the order it takes them.
//
// A pass whose parts are the part set stored, the same parts each with the same count (an issue
// that counts to no part and stores none among them), is unchanged: it writes no part row, so
// each part keeps its count, generation, counted_at and first_counted_at, and it sends no notice
// (h); it still deletes the marks it read (g), reaches every test point a storing pass reaches,
// and commits. The generation stays because the relay's recovery (api/backlink_count_relay.go,
// backlinkGenerationsSQL) sends a frame to each subscription whose stored generation moved past
// its position after a LISTEN: a pass that moved the generation and sent no notice would have
// the recovery send a notice of a count that did not move. counted_at stays because nothing reads
// it: the sweep reads part and count (backlink_sweep.go), the fill only whether the first part
// exists (backlink_fill.go), and the issue read the count (backlink_store.go). The stored-count
// log line must identify only a count that changed, so latency readers do not time a no-op.
func (w *BacklinkWorker) countIn(ctx context.Context, tx pgx.Tx, issue string) (backlinkCounted, error) {
	var counted backlinkCounted
	// (a) The claim.
	claimed, err := claimBacklinkIssue(ctx, tx, issue)
	if err != nil || !claimed {
		return counted, err
	}
	counted.claimed, counted.claimedAt = true, time.Now()
	if err := w.reach(ctx, backlinkCountAfterClaim, tx, issue); err != nil {
		return counted, err
	}
	// (b) The catalog the definition was registered over.
	if err := w.requireCatalog(ctx, tx, issue); err != nil {
		return counted, err
	}
	// (c) The definition's issue marks of the issue, which the commit acknowledges
	// (issue_backlink_issue_marks_of, migration 20261222200000).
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
	// The part set the definition stores of the issue, each part with its count, sorted by its
	// bytes (collate "C", Go's order of strings) for the comparison after (e), and the generation
	// the parts carry.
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
	// (d) and (e): every part, in this one snapshot.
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
	// (f) A changed part set, stored whole under the next generation: the first part first, then
	// each reader's, then the parts no longer counted deleted. An issue that no longer exists
	// keeps no part. An unchanged one writes no part row.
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
	// (g) Exactly the issue marks (c) read: a mark taken since is the next pass's. It runs only
	// when (c) read marks, since an acknowledgement of none deletes nothing.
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
	// (h) The notice of a changed part set, which Postgres delivers at the commit and not before.
	// An unchanged one sends none: its release is notified after its commit (countAndLog).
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
		// The hold holds the issue's part rows (HoldBacklinkCount), which an unchanged pass wrote
		// none of: it locks them for the hold alone.
		if _, err := tx.Exec(ctx, `
			select 1 from public.issue_backlink_counts where issue_key = $1 and definition_id = $2 for update
		`, issue, w.Definition); err != nil {
			return counted, fmt.Errorf("lock the backlink count of %s for the claim hold: %w", issue, err)
		}
	}
	if err := waitBacklinkCountHold(ctx, hold); err != nil {
		return counted, err
	}
	// (i)
	if err := tx.Commit(ctx); err != nil {
		return counted, fmt.Errorf("commit the backlink count of %s: %w", issue, err)
	}
	return counted, nil
}

// sameBacklinkParts says the parts and counts a pass counted, which name each part once, are the
// part set stored: the same parts, each with the same count. storedParts is sorted by its bytes,
// storedCounts in step with it.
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

// parts counts issue for every reader its links tell apart, in tx's snapshot, with the statement
// of the build the worker's definition was made of, the issue read's own for this build: the first
// part, the empty one, for a reader who is the author of no node ($3 null), and, for each candidate
// reader (backlinkReadersSQL), that reader's count less the first part, kept where it is not 0,
// under the reader's key. parts and counts are in step, the first part first.
func (w *BacklinkWorker) parts(ctx context.Context, tx pgx.Tx, issue string) ([]string, []int, error) {
	build := w.builtBy()
	rows, err := tx.Query(ctx, backlinkReadersSQL(), issue, build.nodeKinds)
	if err != nil {
		return nil, nil, fmt.Errorf("read the readers of the backlinks of %s: %w", issue, err)
	}
	readers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (backlinkReader, error) {
		var reader backlinkReader
		err := row.Scan(&reader.part, &reader.credential)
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
	for _, reader := range readers {
		count, err := backlinkCountAs(ctx, tx, build, issue, reader.credential)
		if err != nil {
			return nil, nil, err
		}
		if count != public {
			parts, counts = append(parts, reader.part), append(counts, count-public)
		}
	}
	return parts, counts, nil
}

// backlinkReader is one candidate reader of an issue's count (backlinkReadersSQL): the key of its
// part, and the credential its count binds.
type backlinkReader struct {
	part       string
	credential []byte
}

// backlinkCountAs is issue's count by build's statement for a reader bound as credential: nil for
// a reader who proves no author, or a candidate reader's credential (backlinkReadersSQL), which
// holds the key of a part and not a request's credential: an author's key alone, which the bound
// side of the author rule reads as that author and the credential comparison as no credential, or
// a credential's four fields alone, which the credential comparison reads as that credential and
// the author rule as no author.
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

// backlinkRetry says err is a refusal a later pass meets no more: a commit after the pass's
// snapshot (40001), a deadlock (40P01), or a key a concurrent commit wrote first (23505).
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

// takeRefused is a take pass that took nothing: no error for a refusal a later pass meets no more
// (backlinkRetry), whose marks a later pass takes, and err otherwise.
func takeRefused(err error) ([]int64, error) {
	if backlinkRetry(err) {
		return nil, nil
	}
	return nil, err
}

// backlinkExpansionSQL is the take pass's expansion of the raw marks $2 of definition $1's queue
// into issue marks of the definition: each issue a mark names, and each issue a node it names
// links into, read from the relations the count reads by the node, at the mark's time. It reads
// no other definition's queue rows. A node pair reaches:
//
//   - the refs its source writes, by (from_kind, from_id), an artifact's by its id, which refs
//     names it by (artifact-id), and through its ref_key (artifact);
//   - an artifact's own issue, by its ref_key;
//   - an issue itself, its parent, and the issue each of its blocked_by links names, by its key;
//   - a document block's links in block_refs and its tuples in graph_tuples;
//   - an item block's links, by the node they name and by the block row whose node it is, and a
//     block's join key (<item>_block_key, `<item_id>/<block_id>`), the key the count joins an
//     item's block refs on (refs/graph.go), so a block moved from one key to another reaches the
//     issues the links at both keys cite.
var backlinkExpansionSQL = func() string {
	branches := []string{
		`select r.to_id from public.refs r where r.from_kind = node.kind and r.from_id = node.id and r.to_kind = 'issue'`,
		`select r.to_id from public.refs r where node.kind = 'artifact-id' and r.from_kind = 'artifact' and r.from_id = node.id and r.to_kind = 'issue'`,
		`select r.to_id from public.artifacts a join public.refs r on r.from_kind = 'artifact' and r.from_id = a.id::text
			where node.kind = 'artifact' and a.ref_key = node.id and r.to_kind = 'issue'`,
		`select a.issue_key from public.artifacts a where node.kind = 'artifact' and a.ref_key = node.id and a.issue_key is not null`,
		`select node.id where node.kind = 'issue'`,
		`select i.parent_key from public.issues i where node.kind = 'issue' and i.key = node.id and i.parent_key is not null`,
		`select l.target_key from public.issue_links l where node.kind = 'issue' and l.issue_key = node.id and l.kind = 'blocked_by'`,
		`select b.to_id from public.block_refs b where node.kind = 'block' and b.from_node = node.id and b.to_kind = 'issue'`,
		`select t.to_id from public.graph_tuples t where t.from_kind = node.kind and t.from_id = node.id and t.to_kind = 'issue'`,
	}
	for _, kind := range itemKinds {
		tables, _ := kind.tables()
		block, key := kind.BlockKind(), kind.BlockKind()+"_key"
		branches = append(branches,
			`select r.to_id from public.`+tables.refs+` r where node.kind = '`+block+`' and r.from_node = node.id and r.to_kind = 'issue'`,
			`select r.to_id from public.`+tables.blocks+` b join public.`+tables.refs+` r on r.`+tables.item+` = b.`+tables.item+` and r.block_id = b.block_id
				where node.kind = '`+block+`' and b.node_id = node.id and r.to_kind = 'issue'`,
			// The key's item id is a uuid only on a key pair, so it is read inside the case alone.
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

// The kinds of a stored part's key beside the first part's empty one, which migration
// 20261222200000's check on issue_backlink_counts.part holds every key to: an author's part is
// keyed by backlinkAuthorPart and the author's key, a credential's by backlinkCredentialPart and
// the credential, so no author's key and no credential name one part.
const (
	backlinkAuthorPart     = "author:"
	backlinkCredentialPart = "credential:"
)

// backlinkReadersSQL is the candidate readers of issue $1's count, the node kinds this build reads
// bound as $2, each as the key of its part and the credential its count binds as $3: for each
// source node reserved for its author that a link row into the issue names, the reader the
// predicate of the node's kind compares the node's author with (nodeVisibility.compares). A node of
// a kind that compares the author names its author's part, backlinkAuthorPart and the author's key
// (graphstore.AuthorKeySQL, the stored side of the rule), counted bound as that author alone. A node
// of a kind that compares the whole credential, an interaction, names its credential's part,
// backlinkCredentialPart and the credential (graphstore.CredentialKeySQL), counted bound as that
// credential with no author, whether or not its author has a part. The stored read finds the same
// keys by the bound sides of the two comparisons (backlinkStoredSQL).
//
// It reads every such link row, held by a block or not, and every tuple into the issue whatever
// kind of node states it - a block's link, and the part_of that places a constraint or a lens
// under the issue - each joined to its node at the kind and the id the tuple stores, so it names
// every reader whose count can differ from the first part, and maybe more, whose part then counts
// 0 and is not kept. It is rendered at its first use, since the kinds that compare the credential
// are read off the registry init builds (credentialComparedKinds).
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
	return `
		select distinct r.part, r.credential
		from (` + strings.Join(sources, "\n\t\tunion ") + `) s (kind, id)
		join public.graph_nodes n on n.kind = s.kind and n.id = s.id
		cross join lateral (
			select '` + backlinkAuthorPart + `' || a.author::text, pg_catalog.jsonb_build_object('author', a.author)
			from (select ` + author + `) a (author) where a.author is not null and not (` + comparesCredential + `)
			union all
			select '` + backlinkCredentialPart + `' || c.credential::text, c.credential
			from (select ` + credential + `) c (credential) where c.credential is not null and (` + comparesCredential + `)
		) r (part, credential)
		where n.visibility = '` + graphstore.VisibilityAuthor + `'
		order by 1`
})

// The claim hold is a test hook of the worker (POST and DELETE /api/v1/_test/backlink-claim-hold):
// it holds the process's next count of one issue before its commit, holding the issue's claim row
// and its part rows, so a test can show what waits on the count's rows and what does not. A
// process with no hold armed reads one atomic pointer per count.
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

// armedBacklinkCountHold is the hold armed for issue, nil where none is.
func armedBacklinkCountHold(issue string) *BacklinkCountHold {
	hold := backlinkCountHold.Load()
	if hold == nil || hold.issue != issue {
		return nil
	}
	return hold
}

// waitBacklinkCountHold stands at hold, the one armedBacklinkCountHold answered, until it is
// released or ctx ends; a nil hold returns at once.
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

// The issue hold is the fill's, the mark loop's and the sweep's test hook, served under the test
// hooks: a set of issue keys that no count pass of the process counts, the fill's and the mark
// loop's alike, their marks kept, and that its sweep leaves, so a browser case can open the page
// of an issue the fill has not reached and a check can hold one issue's count while every other
// issue's goes on. The process's start fills it (DISPATCH_TEST_BACKLINK_HOLD_ISSUES), POST
// /api/v1/_test/backlink-hold adds keys to it while the process runs, a key that names no issue
// yet among them, and DELETE of that path frees the keys it names, or every key. A held issue is
// skipped and never waited on, and a mark loop and a fill that skipped one pass again at the
// release of a key (backlinkHoldFreed). A process with no hold set reads one atomic pointer per
// count.
var backlinkHeldIssues atomic.Pointer[map[string]bool]

// backlinkHoldFreed is the issue hold's wake: each release of a key the hold held signals every
// mark loop and fill of the process that waits on it.
var backlinkHoldFreed = newBacklinkBroadcast()

// backlinkHoldChange orders the changes of the issue hold: each stores a copy of the set it read,
// so two calls at once must not each copy the set the other is replacing. A count reads the set
// with no lock.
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

// storeBacklinkHold makes held the issue hold, and an empty one no hold at all.
func storeBacklinkHold(held map[string]bool) {
	if len(held) == 0 {
		backlinkHeldIssues.Store(nil)
		return
	}
	backlinkHeldIssues.Store(&held)
}

// backlinkIssueHeld says the issue hold holds issue.
func backlinkIssueHeld(issue string) bool {
	held := backlinkHeldIssues.Load()
	return held != nil && (*held)[issue]
}
