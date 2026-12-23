package delivery

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Change is one delivery_changes row (migration 0100): what changed, its run's kind when it is a
// run or a job, and the time that decides which windows it can touch, before and after (a pull
// request's merged_at; a run's later head commit or start). The row triggers write one only when a
// row's content changed, so a reconcile pass that finds nothing new logs none.
//
// A settings row is a write of the delivery settings: its Repo, Ref, TOld and TNew are empty.
//
// The log can also hold rows of a kind this build declares none of: the previous release's Legion
// kinds, which its builds log while a release rolls (migration 20261117100001 admits them). A
// reader skips such a row.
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
// the log compares with these rather than spell one again. The delivery intake's five are written
// into delivery_changes by their triggers (delivery_change_log, migration 0100).
const (
	ChangeKindPullRequest  = "pull_request"
	ChangeKindRun          = "run"
	ChangeKindRunJob       = "run_job"
	ChangeKindSessionGroup = "session_group"
	ChangeKindSettings     = "settings"
)

// ChangeKinds are the kinds this build writes to the delivery change log.
var ChangeKinds = []string{ChangeKindPullRequest, ChangeKindRun, ChangeKindRunJob, ChangeKindSessionGroup, ChangeKindSettings}

// ChangeRetention is how long delivery_changes keeps a row: a page away longer reads its window once.
const ChangeRetention = 24 * time.Hour

// ChangesChannel is the Postgres notification channel a delivery change announces itself on: the
// trigger that writes each delivery_changes row (migration 0100, delivery_change_log) sends it,
// and Postgres delivers it at the write's commit. The Delivery page's live hub listens on it, and
// this package owns the row, so the name is declared here alone, as SettingsChannel is beside the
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
//     the update that locks the row; a complete head write (UpsertPullRequestHead), whose last
//     batch, the statements before its commit, ends with the write of its issue to the pull
//     request's row (followHeadIssue); and the walk of the stored pull requests
//     (AttributePullRequests), which locks the rows it writes for no key update, appends its events
//     and moves its head rows, and then writes every row of its batch in its last statement.
//   - First, with this statement queued ahead of its writes (queueLockChanges): every write of
//     the session groups (writeSessionGroup, after the reads that decide it).
//   - First, in SQL: the outbox drain, delivery_changes_drain (migration 20261117100001), which
//     takes it before it locks the pending rows it moves. This build never calls it; the
//     previous release's builds do while a release rolls.
//
// Last is not after every row lock in a statement that changes several rows of a table with a
// foreign key: Postgres fires the after-row triggers at the statement's end row by row, each row's
// foreign key check before its change trigger, so the checks of rows 2..n take FOR KEY SHARE on
// the rows they reference after row 1's trigger took the lock (AttributePullRequests' issues, and
// the fixtures' inserts of many pull requests or jobs). No cycle follows: FOR KEY SHARE waits only
// for FOR UPDATE, a delete or a change of the row's key. Intake takes no such lock on an issue,
// project or run.
//
// A path that takes it last holds it for its last statement and its commit; one that takes it
// first, for the rest of its transaction, so those transactions are short and do their reads
// before it.
const lockChangesStatement = `select pg_advisory_xact_lock(6900, 0)`

// queueLockChanges queues the change log's lock (lockChangesStatement) into batch, so the
// statements queued after it run under it in the batch's one round trip.
func queueLockChanges(batch *pgx.Batch) {
	store.QueueExec(batch, "take the delivery change log's lock", lockChangesStatement)
}

// ChangesSince reads up to limit changes after seq, oldest first. Every seq is drawn under the
// change log's lock (lockChangesStatement), so a reader that has read through seq never meets a
// row below it later: its cursor never skips a change row.
func ChangesSince(ctx context.Context, q store.Queryer, seq int64, limit int) ([]Change, error) {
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
func OldestChangeSeq(ctx context.Context, q store.Queryer) (int64, error) {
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
// now, the reader's own clock as it read it for this page (ChangeCursor). It is the rule the
// log's reader, the delivery live hub, judges its cursor by: a reader whose cursor is lost reads
// again everything the changes could have named, and any other reads on after its cursor.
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
func CursorLost(ctx context.Context, q store.Queryer, cursor ChangeCursor, now time.Time) (bool, error) {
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
// recorded, and Seq 0 with no At where the log is empty. It is where the delivery live hub's
// cursor rests once it is moved to the log's head, on its first read and on a lost one, and the
// position a hub's recompute reads through. The two are one row of one statement,
// so they name one change. ReadAt is zero: a move to the head is a read of the log to its end,
// which the reader that moves its cursor there stamps by its own clock (ChangeCursor).
func ChangesHead(ctx context.Context, q store.Queryer) (ChangeCursor, error) {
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
