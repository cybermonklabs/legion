package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Change is one delivery_changes row (migration 0100): what changed, its run's kind when it is a
// run or a job, and the time that decides which windows it can touch, before and after (a pull
// request's merged_at; a run's later head commit or start). The row triggers write one only when a
// row's content changed, so a reconcile pass that finds nothing new logs none.
//
// An issue_facts row holds no repository: Repo carries the project key and Ref the issue key,
// because a stored Legion fact belongs to a project and an issue (migration 20261117100002). Its
// TOld and TNew are the issue's closed_at before and after the change (the same migration),
// since a reader that counts an issue by day counts it on its close day alone: an insert carries
// TNew alone, a delete TOld alone, and each is nil where the issue was or is open, so a change of
// an open issue's facts carries neither.
//
// An issue_filings row holds none either: Repo carries the project key and Ref the filed issue's
// key (migration 20261117100019). TOld and TNew are the filing's filed_at before and after: an
// insert carries TNew alone, a delete TOld alone.
//
// A settings row is a write of the delivery settings: its Repo, Ref, TOld and TNew are empty.
type Change struct {
	Seq     int64
	At      time.Time
	Kind    string // one of the ChangeKind constants
	RunKind string // "deploy" | "pr_checks" for a run or a job; "" for the rest
	Repo    string
	Ref     string
	TOld    *time.Time
	TNew    *time.Time
}

// The kinds of delivery change (Change.Kind), each the kind a table's trigger logs, so a reader of
// the log compares with these rather than spell one again. The delivery intake's five
// (pull_request, run, run_job, session_group, settings) are written into delivery_changes by their
// triggers (delivery_change_log, migration 0100); the Legion kinds (issue_facts and
// issue_filings) and the eval kinds (eval_readings, eval_versions and eval_days, whose triggers
// migrations 20261117100012 to 20261117100014 add) are recorded in the outbox, and DrainPending
// moves the outbox's rows into the log.
const (
	ChangeKindPullRequest  = "pull_request"
	ChangeKindRun          = "run"
	ChangeKindRunJob       = "run_job"
	ChangeKindSessionGroup = "session_group"
	ChangeKindSettings     = "settings"
	ChangeKindIssueFacts   = "issue_facts"
	ChangeKindEvalReadings = "eval_readings"
	ChangeKindEvalVersions = "eval_versions"
	ChangeKindEvalDays     = "eval_days"
	ChangeKindIssueFilings = "issue_filings"
)

// EvalDaysWrittenBySettingsRewrite is the RunKind of an eval_days change that the refresher's
// rewrite of a delivery settings change wrote (evals.MarkSettingsRewrite). The rewrite's
// transaction sets the transaction-local setting dispatch.eval_days_cause to it before its first
// write of a day row, and eval_days_change_log records that setting as the change's run_kind
// (migration 20261117100014). Such a change's day rows arrive together, in one transaction, as a
// rebuild's and a publishing of the defaults' do (EvalDaysImmediate).
//
// It is also the RunKind of the eval_days change of no eval (SettingsApplied): the one change the
// refresher logs where the commit that brings the day rows to the delivery settings moves the
// deploy repository recorded with them, which a read of every project's evals chooses rows by, or
// records them first: the rewrite's transaction where it rewrote rows, and the page's commit where
// the change moved none. A read takes the deploy repository and the rows together, so this change,
// and not the change of the settings row itself, marks the moment both stand. A change that moves
// rows and not the deploy repository logs none: the rewrite's own changes are each under the
// project of an eval it moved.
const EvalDaysWrittenBySettingsRewrite = "settings_rewrite"

// EvalDaysWrittenByRebuild is the RunKind of an eval_days change that the refresher's rebuild of a
// span wrote, or a verified rebuild's flip (evals.MarkRebuild): the one transaction in which a page
// whose changes move a series' first input day, or the repositories that hold a delivery run,
// writes the days it names with every other day those moves reach, or the one in which a rebuild
// makes what it staged visible (evals' flipRebuild). Its day rows arrive together, as the settings
// rewrite's do (EvalDaysImmediate).
const EvalDaysWrittenByRebuild = "rebuild"

// EvalDaysWrittenByDefaults is the RunKind of the eval_days changes the refresher's page logs in
// the commit that publishes the projects' default repositories (evals.syncDefaults), where a
// person's write of a default repository moved one: one change of no eval for each project whose
// published default it moves, Repo that project's key; and, where it moves the project whose
// published default is the deploy repository, the project whose evals evals.Store.DeployRepoEvals
// reads, one more whose Ref is DefaultsJudgingRef and Repo the deploy repository (JudgingMoved).
// The commit makes the new defaults, these changes and the marks of every cut of the stored eval
// figures the move moves rows into or out of, the project's own cut (repo "") as much as a
// repository's, visible together, with the first paint of each marked cut whose mark names only
// computed evals, folded under the new defaults and staged before the commit, which a read of the
// cut lays over its stored figures from the commit on; it writes no stored figure of the move. Once
// that commit and its drain have published them, the page writes those first paints into the
// stored figures (evals.mergeStagedPaints), which moves no read.
const EvalDaysWrittenByDefaults = "defaults"

// EvalDaysWrittenByFirstPaint is the RunKind of the eval_days change of no eval and no span that
// the transaction committing a stale cut's first-paint fold logs (evals.foldPaintOf): Repo the
// project, Ref the cut's repository ("" for its own rows). A first paint of the cut answers its
// last committed figures until then, so the project's evals views are recomputed at once
// (EvalDaysImmediate).
const EvalDaysWrittenByFirstPaint = "first_paint"

// The cause a live view's recompute counts for an immediate eval_days change (EvalDaysImmediate),
// one for each run kind such a change carries: EvalDaysCauseSettingsRewrite for
// EvalDaysWrittenBySettingsRewrite, EvalDaysCauseRebuild for EvalDaysWrittenByRebuild,
// EvalDaysCauseDefaults for EvalDaysWrittenByDefaults and EvalDaysCauseFirstPaint for
// EvalDaysWrittenByFirstPaint. The Delivery page's live hub marks a view by it (api's
// markChangesLocked) and prints it in each recompute's log line (api's finishRecompute).
const (
	EvalDaysCauseSettingsRewrite = "settings-rewrite"
	EvalDaysCauseRebuild         = "rebuild"
	EvalDaysCauseDefaults        = "defaults"
	EvalDaysCauseFirstPaint      = "first-paint"
)

// DefaultsJudgingRef is the Ref of the change that says the project whose published default is
// the deploy repository moved (EvalDaysWrittenByDefaults).
const DefaultsJudgingRef = "judging"

// SettingsRecordedRef is the Ref of the change that says the refresher recorded the delivery
// settings the day rows stand built under (SettingsRecorded).
const SettingsRecordedRef = "settings-recorded"

// SettingsApplied reports whether change is the refresher's word that the day rows stand at the
// delivery settings (EvalDaysWrittenBySettingsRewrite): an eval_days change of no eval. The
// Delivery page's live hub calls it: such a change marks every evals view, whatever its project
// (api's touchedBy).
func SettingsApplied(change Change) bool {
	return change.Kind == ChangeKindEvalDays && change.Repo == "" && change.Ref == ""
}

// SettingsRecorded reports whether change is the refresher's word that it recorded the delivery
// settings the day rows stand built under (evals.recordBuiltUnder): an eval_days change of no
// project, Ref SettingsRecordedRef, carrying EvalDaysWrittenBySettingsRewrite, logged by every
// commit that records them. A reader of the evals reads the rows under the recorded settings
// (evals.BuiltSettingsIn); the change names no project and is no SettingsApplied. Only tests call
// it in this build.
func SettingsRecorded(change Change) bool {
	return change.Kind == ChangeKindEvalDays && change.Repo == "" && change.Ref == SettingsRecordedRef &&
		change.RunKind == EvalDaysWrittenBySettingsRewrite
}

// JudgingMoved reports whether change is the refresher's word that the project whose published
// default is the deploy repository moved (EvalDaysWrittenByDefaults, DefaultsJudgingRef). Only
// tests call it in this build.
func JudgingMoved(change Change) bool {
	return change.Kind == ChangeKindEvalDays && change.RunKind == EvalDaysWrittenByDefaults && change.Ref == DefaultsJudgingRef
}

// EvalDaysImmediate reports the recompute cause and whether change is an eval_days change whose
// day rows or figures arrived together in one transaction of the refresher's, with no burst left
// to gather. Its run-kind-to-cause table also decides immediacy, so the cause and the decision to
// skip the quiet cannot disagree. The Delivery page's live hub recomputes a view such a change
// marks at once (api's markChangesLocked). Every other change has no immediate cause.
func EvalDaysImmediate(change Change) (string, bool) {
	if change.Kind == ChangeKindEvalDays {
		switch change.RunKind {
		case EvalDaysWrittenBySettingsRewrite:
			return EvalDaysCauseSettingsRewrite, true
		case EvalDaysWrittenByRebuild:
			return EvalDaysCauseRebuild, true
		case EvalDaysWrittenByDefaults:
			return EvalDaysCauseDefaults, true
		case EvalDaysWrittenByFirstPaint:
			return EvalDaysCauseFirstPaint, true
		}
	}
	return "", false
}

// FirstPaintFolded reports whether change is the word that a stale cut's first-paint fold
// committed (EvalDaysWrittenByFirstPaint). Only tests call it in this build.
func FirstPaintFolded(change Change) bool {
	return change.Kind == ChangeKindEvalDays && change.RunKind == EvalDaysWrittenByFirstPaint && change.TOld == nil && change.TNew == nil
}

// ChangeRetention is how long delivery_changes keeps a row: a page away longer reads its window once.
const ChangeRetention = 24 * time.Hour

// ChangesChannel is the Postgres notification channel a delivery change announces itself on: the
// trigger that writes each delivery_changes row (migration 0100, delivery_change_log), the trigger
// that records each pending row (delivery_change_log_pending, 20261117100001) and the drain that
// moves pending rows into the log (DrainPending) each send it, and Postgres delivers it at their
// commit. The Delivery page's live hub and the Legion facts consumer listen on it, and this
// package owns the row, so the name is declared here alone, as SettingsChannel is beside the
// settings row.
const ChangesChannel = "delivery_changes"

// lockChangesStatement takes, for the rest of its transaction, the change log's lock: the
// transaction advisory lock (6900, 0) every insert into delivery_changes takes before it draws a
// seq, and holds to its commit (migration 0100). A seq is therefore drawn only once every row below it has committed or
// rolled back, so a reader's cursor never skips a change row: a reader that has read through seq
// never meets a row below it later.
//
// Each table whose rows a path that takes the lock locks has one position for the lock against
// those row locks, and every writer of the table takes it there: first, before any row lock of
// the table, or last, in the change triggers of the statement that ends its transaction, after
// the rows that statement writes. A writer that took it first beside one that takes it last on
// the same rows would wait for the row the other holds while the other waited for the lock, a
// deadlock. The writers that take it, by position:
//
//   - Last, in one statement: every one-statement write of a delivery row (a pull request, a run,
//     the settings), and a run's jobs write (UpsertRunJobs), which locks the run for no key
//     update, then its jobs in name order, then the change log.
//   - Last, in the statement that ends its transaction: the issue.deployed write
//     (recordDeployedEvent), which appends the event and then marks its pull request's row, in
//     the update that locks the row.
//   - After its row locks, in the repository rename pass (store.RewriteRenamedRepositories):
//     the pass locks the rows each delivery line finds naming an old name, which it then updates
//     or deletes, before any of its triggers can run. It locks runs before jobs and locks a run's
//     jobs in name order. The rows it writes under a new key, each run and each pull request
//     under its new name, are rows it cannot lock first: one statement of its line inserts them
//     all, its first that fires a change trigger, and a statement's triggers run at its end, so
//     the pass waits for a row another writer holds under the new name before it takes the
//     lock, and a row stored there meanwhile is a collision, whose row under the old name it
//     deletes. Its other writes are of rows it already holds: the settings' one row, whose key no
//     write changes, and the jobs it points at its copy of their run, which no other writer can
//     store a job of. Each delivery line writes no row but those it locked and those it wrote
//     since: a row stored naming an old name after its locks stays as it is for the next boot's
//     pass, so the line never waits on it while it holds the lock.
//   - First, with this statement queued ahead of its writes (queueLockChanges): every write of
//     the session groups (writeSessionGroup, after the reads that decide it).
//   - First, in SQL: the drain (DrainPending), whose function delivery_changes_drain takes it
//     before it locks the pending rows it moves.
//
// Last is not after every row lock in a statement that changes several rows of a table with a
// foreign key: Postgres fires the after-row triggers at the statement's end row by row, each row's
// foreign key check before its change trigger, so the checks of rows 2..n take FOR KEY SHARE on
// the rows they reference after row 1's trigger took the lock (AttributePullRequests' issues, and
// the fixtures' inserts of many pull requests or jobs). No cycle follows: FOR KEY SHARE waits only
// for FOR UPDATE, a delete or a change of the row's key. Intake takes no such lock on an issue,
// project or run. The rename pass locks the runs it will delete before locking the jobs and
// before taking the change log's lock.
//
// A path that takes it last holds it for its last statement and its commit; one that takes it
// first, for the rest of its transaction, so those transactions are short and do their reads
// before it.
//
// No Legion facts or filings write takes it: their changes wait in the outbox
// (delivery_changes_pending, migration 20261117100001), and the drain moves them into the log in
// a short transaction of its own after they commit.
const lockChangesStatement = `select pg_advisory_xact_lock(6900, 0)`

// queueLockChanges queues the change log's lock (lockChangesStatement) into batch, so the
// statements queued after it run under it in the batch's one round trip.
func queueLockChanges(batch *pgx.Batch) {
	store.QueueExec(batch, "take the delivery change log's lock", lockChangesStatement)
}

// drainBatch is the most pending rows one transaction of the drain moves. On the pod it was
// measured on, a batch of 1,000 answered in 13 to 30 ms while the pod was quiet and in up to 94 ms,
// a sampled hold up to 126 ms, while the api package's tests ran beside it, and 10,000 rows in one
// statement held the change log's lock 118 to 328 ms; a quarter of that batch stays well under
// R19's 100 ms under load too, and no burst, however large, holds the lock longer than one batch.
const drainBatch = 250

// DrainPending moves every committed pending change row (delivery_changes_pending, the outbox the
// Legion tables' triggers record their changes in) into delivery_changes, and answers how many it
// moved. It moves them a batch at a time
// (DrainPendingBatch), each batch one statement of its own, delivery_changes_drain (migration
// 20261117100001), never a statement of a caller's transaction, and moves another batch while a
// whole one moved. So it holds the change log's lock for one batch's statement and its commit at
// a time, whatever the burst: each batch takes the lock first, before the pending rows it deletes,
// and moves the lowest pending ids in id order. It stamps each moved row from the database clock
// under the lock so its time follows the earlier sequences. Where nothing is pending it answers
// 0 and takes no lock. Two drains take turns on the lock, and each pending row is moved once.
//
// A pending row's id is drawn at its insert and not at its commit, so seq follows the order the
// drains move rows in, not the order their writers committed in; every seq is still drawn under
// the lock (lockChangesStatement), so a reader's cursor never skips a moved row. Its callers:
// each Legion facts pass, right after its commit; the live hub, before each read of the log; and
// the server's boot, before it serves.
//
// A writer killed between its commit and its drain loses no change: its pending rows committed
// with its write, and the next drain of any process moves them, whichever runs first:
//
//   - a live hub's (api's deliveryHub), before its next read of the log, which the rows'
//     notification on ChangesChannel wakes at the writer's commit. Only a process where a page
//     subscribes has one running: a hub starts its listener at its first subscription and stops it
//     when its last one leaves, and drains nothing while no page subscribes;
//   - the next Legion facts pass's, every pending row, after its commit (legionfacts' writePass);
//   - with no process alive, the next process's boot drain, before it serves (cmd/dispatch's main).
func DrainPending(ctx context.Context, pool *store.Pool) (int64, error) {
	var total int64
	for {
		moved, more, err := DrainPendingBatch(ctx, pool)
		total += moved
		if err != nil || !more {
			return total, err
		}
	}
}

// DrainPendingBatch moves one batch of the committed pending change rows into delivery_changes, the
// drainBatch lowest ids, in one statement of its own (drainOneBatch), and answers how many it
// moved and whether rows may remain: a whole batch moved, so another may be pending behind it.
// DrainPending moves batches while it says so; a caller that answers a request drains with it
// alone, so its answer waits for one batch whatever the backlog, which leaves its own rows pending
// where more than a batch was pending ahead of them.
func DrainPendingBatch(ctx context.Context, pool *store.Pool) (int64, bool, error) {
	moved, err := drainOneBatch(ctx, pool)
	return moved, err == nil && moved == drainBatch, err
}

// DrainAfterCommit is the drain a writer whose changes wait in the outbox runs right after its
// write committed: it moves one batch (DrainPendingBatch), the lowest ids first, so the writer's
// own rows are among them where no more than a batch was pending ahead of them. One batch and no
// more, so a writer that drains before it answers waits for one batch whatever backlog another
// writer left. A write that finds more than a batch ahead of its rows leaves them pending, as it
// does when its drain fails. A failed drain fails nothing and logs warning, the caller's own text,
// unless ctx has ended: the rows committed with the write, and the next drain of any process moves
// them, or else the next process's boot before it serves (DrainPending states the bound). Its
// callers are every eval write (evals' drainChanges), with its own warning.
func DrainAfterCommit(ctx context.Context, pool *store.Pool, warning string) {
	if _, _, err := DrainPendingBatch(ctx, pool); err != nil && ctx.Err() == nil {
		slog.Warn(warning, "error", err)
	}
}

// drainOneBatch is the statement that moves up to drainBatch pending rows into delivery_changes,
// and answers how many it moved (DrainPendingBatch).
func drainOneBatch(ctx context.Context, pool *store.Pool) (int64, error) {
	var moved int64
	if err := pool.QueryRow(ctx, `select delivery_changes_drain($1)`, drainBatch).Scan(&moved); err != nil {
		return 0, fmt.Errorf("move the pending delivery changes into the change log: %w", err)
	}
	return moved, nil
}

// ChangesSince reads up to limit changes after seq, oldest first. Every seq is drawn under the
// change log's lock (lockChangesStatement), so a reader that has read through seq never meets a
// row below it later: its cursor never skips a change row.
func ChangesSince(ctx context.Context, q Querier, seq int64, limit int) ([]Change, error) {
	rows, err := q.Query(ctx, `
		select seq, at, kind, coalesce(run_kind, ''), coalesce(repo, ''), coalesce(ref, ''), t_old, t_new
		from delivery_changes
		where seq > $1
		order by seq
		limit $2
	`, seq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	changes := []Change{}
	for rows.Next() {
		var change Change
		if err := rows.Scan(&change.Seq, &change.At, &change.Kind, &change.RunKind, &change.Repo, &change.Ref, &change.TOld, &change.TNew); err != nil {
			return nil, err
		}
		changes = append(changes, change)
	}
	return changes, rows.Err()
}

// OldestChangeSeq is the oldest kept change's seq, or 0 when the log is empty: a reader whose
// cursor is below it has missed changes PruneChanges removed.
func OldestChangeSeq(ctx context.Context, q Querier) (int64, error) {
	var seq int64
	err := q.QueryRow(ctx, `select coalesce(min(seq), 0) from delivery_changes`).Scan(&seq)
	return seq, err
}

// ChangeCursor is where one reader of the change log stands in that log, and is a cursor of that
// log alone: the seq of the last change it read (0 before it read any), when the log recorded that
// change (At, nil where the reader holds none: a position no change held), and when the reader last
// read the log to its end, by the reader's own clock (ReadAt). A page of the log moves it by one
// rule (Through), and a move to the log's head (ChangesHead, on a first read or a lost cursor) is a
// read of the log to its end too.
//
// A reader reads its clock afresh for each page, before that page's read: the one reading is the
// now its lost-cursor check is judged at (CursorLost) and the ReadAt a read to the end stamps, so
// a catch-up that runs for hours is judged at the moment of each page and not at its start.
type ChangeCursor struct {
	Seq    int64
	At     *time.Time
	ReadAt time.Time
}

// Through is c moved over changes, a page ChangesSince read after c.Seq with limit, where checked
// is the reader's clock as it read it before that page (ChangeCursor). Seq and At move to the
// page's last change, and an empty page leaves them where they stood. A page shorter than limit
// found no change after the last one it took, a read of the log to its end, and stamps ReadAt
// with checked; a full page carries the earlier ReadAt forward, since the reader has not seen the
// log's end since. At points at a copy of the change's time, so the cursor keeps none of the page
// alive.
func (c ChangeCursor) Through(changes []Change, limit int, checked time.Time) ChangeCursor {
	if n := len(changes); n > 0 {
		at := changes[n-1].At
		c.Seq, c.At = changes[n-1].Seq, &at
	}
	if len(changes) < limit {
		c.ReadAt = checked
	}
	return c
}

// CursorLost reports whether cursor may have passed over changes its reader never read, as of
// now, the reader's own clock as it read it for this page (ChangeCursor). It is the one rule every
// reader of the log judges its cursor by (the delivery live hub and the Legion facts consumer): a
// reader whose cursor is lost reads again everything the changes could
// have named, and any other reads on after its cursor.
//
// The cursor is lost where the log holds rows and its newest seq is below the cursor's: the
// sequence went backwards (a TRUNCATE ... RESTART IDENTITY, a restore), so a reader that read on
// after its cursor would read nothing until the new seqs passed it, whatever the age of the
// change it rested on. An empty log is not that: a quiet day's prune can take every row, and the
// next row continues the sequence above the cursor; once a row lands below the cursor after a
// restart, this rule sees it.
//
// The cursor is lost too where the change at its seq has left the log, or the log holds another
// change there (one recorded at another time than the cursor's At: a log reset and refilled past
// the cursor), and either of two holds:
//
//   - the change was recorded less than ChangeRetention ago by the database's clock, the clock
//     its at was written by and PruneChanges cuts by, so no prune took it: a log reset, or rows
//     deleted by hand;
//   - the reader has not read the log to its end for longer than ChangeRetention before now, by
//     its own clock, the one ReadAt is stamped by: since that read a prune may have taken changes
//     after its cursor that it never read, while it stood still or while it caught up a backlog
//     a full page at a time.
//
// A change gone after its retention while its reader read the log to its end within the retention
// was pruned in its time and is no loss: that read took every change the log then held, so every
// change the reader has not read was recorded since, is younger than the retention and is still in
// the log. That is the routine prune of a quiet day, which takes the change a cursor rests on
// whenever a day brings no newer one. A cursor with no At, including one at seq 0, is judged by
// ReadAt alone: the prune can take unread changes even if the cursor has never held a row.
//
// The change at the cursor, the log's newest seq and the database's clock are one statement's,
// so they describe one log.
func CursorLost(ctx context.Context, q Querier, cursor ChangeCursor, now time.Time) (bool, error) {
	var held *time.Time
	var latest int64
	var clock time.Time
	if err := q.QueryRow(ctx, `
		select (select at from delivery_changes where seq = $1),
		       (select coalesce(max(seq), 0) from delivery_changes),
		       now()
	`, cursor.Seq).Scan(&held, &latest, &clock); err != nil {
		return false, err
	}
	if latest > 0 && latest < cursor.Seq {
		return true, nil
	}
	moved := held == nil || (cursor.At != nil && !held.Equal(*cursor.At))
	young := cursor.At != nil && clock.Sub(*cursor.At) < ChangeRetention
	stalled := now.Sub(cursor.ReadAt) > ChangeRetention
	return moved && (young || stalled), nil
}

// ChangesHead is the change cursor at the newest change the log holds: its seq and when it was
// recorded, and Seq 0 with no At where the log is empty. It is where a reader's cursor rests once
// it is moved to the log's head (the Legion facts consumer's on its first read and on a lost
// cursor, the delivery live hub's on its first read and on a lost
// one), and the position a hub's recompute reads through. The two are one row of one statement,
// so they name one change. ReadAt is zero: a move to the head is a read of the log to its end,
// which the reader that moves its cursor there stamps by its own clock (ChangeCursor).
func ChangesHead(ctx context.Context, q Querier) (ChangeCursor, error) {
	var head ChangeCursor
	err := q.QueryRow(ctx, `select seq, at from delivery_changes order by seq desc limit 1`).Scan(&head.Seq, &head.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return ChangeCursor{}, nil
	}
	if err != nil {
		return ChangeCursor{}, err
	}
	return head, nil
}

// PruneChanges deletes every change recorded more than ChangeRetention before the database's now(),
// and answers how many it deleted. Each row's at is the database's clock too, so the cutoff and the
// rows it compares share one clock whichever process prunes.
func PruneChanges(ctx context.Context, pool *store.Pool) (int64, error) {
	tag, err := pool.Exec(ctx, `delete from delivery_changes where at < now() - $1::interval`, ChangeRetention)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
