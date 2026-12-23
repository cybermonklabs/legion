package delivery

import (
	"context"
	"errors"
	"fmt"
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
	Kind    string
	RunKind string
	Repo    string
	Ref     string
	TOld    *time.Time
	TNew    *time.Time
}

// The kinds of delivery change (Change.Kind), each the kind a table's trigger logs, so a reader of
// the log compares with these rather than spell one again. On this build's connections every kind
// is recorded in the outbox (delivery_changes_pending), and DrainPending moves the outbox's rows
// into the log: the Legion kinds (issue_facts and issue_filings) by their own triggers (migrations
// 20261117100002 and 20261117100019), and the delivery intake's five (pull_request, run, run_job,
// session_group, settings) by delivery_change_log, which records a change in the outbox on a
// connection that sets store.ChangeLogSetting (migration 20261210105529). A build before this one
// sets nothing, and its writes of the intake's five insert them into delivery_changes directly
// (migration 0100).
const (
	ChangeKindPullRequest  = "pull_request"
	ChangeKindRun          = "run"
	ChangeKindRunJob       = "run_job"
	ChangeKindSessionGroup = "session_group"
	ChangeKindSettings     = "settings"
	ChangeKindIssueFacts   = "issue_facts"
	ChangeKindIssueFilings = "issue_filings"
)

// ChangeKinds are the kinds written to the delivery change log.
var ChangeKinds = []string{ChangeKindPullRequest, ChangeKindRun, ChangeKindRunJob, ChangeKindSessionGroup, ChangeKindSettings, ChangeKindIssueFacts, ChangeKindIssueFilings}

// PendingChangeKinds are the change kinds that go through the delivery outbox: every kind, since
// migration 20261210105529 widened the outbox's check to the intake's five.
var PendingChangeKinds = []string{ChangeKindPullRequest, ChangeKindRun, ChangeKindRunJob, ChangeKindSessionGroup, ChangeKindSettings, ChangeKindIssueFacts, ChangeKindIssueFilings}

// ChangeRetention is how long delivery_changes keeps a row: a page away longer reads its window once.
const ChangeRetention = 24 * time.Hour

// ChangesChannel is the Postgres notification channel a delivery change announces itself on: the
// function that records each pending row (delivery_change_log_pending, 20261117100001), which every
// change trigger of this build's writes reaches, the direct insert of each delivery_changes row
// that a build before this one makes (migration 0100, delivery_change_log), and the drain that
// moves pending rows into the log (DrainPending) each send it, and Postgres delivers it at their
// commit. The Delivery page's live hub and the Legion facts consumer listen on it and drain on it,
// and this package owns the row, so the name is declared here alone, as SettingsChannel is beside
// the settings row.
const ChangesChannel = "delivery_changes"

// Only this build's drain takes the lock, held before BEGIN; this build's other writers record changes without it, so no cycle forms with an older build's writers.
const lockChangesStatement = `select pg_advisory_xact_lock(6900, 0)`

func ChangeLogKey() store.AdvisoryKey {
	return store.AdvisoryKey{
		What:    "the delivery change log",
		Session: `select pg_advisory_lock(6900, 0)`,
		Xact:    lockChangesStatement,
		Unlock:  `select pg_advisory_unlock(6900, 0)`,
	}
}

const drainBatch = 250

// DrainPending moves every committed pending change row (delivery_changes_pending, the outbox every
// change trigger of this build's writes records its change in) into delivery_changes, and answers
// how many it moved. It moves them a batch at a time (DrainPendingBatch), each batch a transaction
// of its own around one statement, delivery_changes_drain (migration 20261117100001), never a
// statement of a caller's transaction, and moves another batch while a whole one moved. So it holds
// the change log's lock for one batch's transaction at a time, whatever the burst. Each batch waits
// for the lock before its transaction begins, in session-level tries (drainOneBatch), so no
// transaction of the drain waits for it, and the wait lasts as long as ctx does: the caller's
// deadline bounds it. It moves the lowest pending ids in id order, and stamps each moved row from
// the database clock under the lock, so its time follows the earlier sequences. Where nothing is
// pending it answers 0 and takes no lock. Two drains take turns on the lock, and each pending row is
// moved once.
//
// A pending row's id is drawn at its insert and not at its commit, so seq follows the order the
// drains move rows in, not the order their writers committed in; every seq is still drawn under
// the lock (lockChangesStatement), so a reader's cursor never skips a moved row. Its callers: the
// live hub, before each read of the log, which a pending row's notification on ChangesChannel wakes
// at its writer's commit; each Legion facts pass, right after its commit, which the same
// notification wakes; and the server's boot, before it serves. So a change row reaches the log at
// the drain rather than at its writer's commit: on the test Postgres, 8 ms after that commit at the
// median and 20 ms at most, and 2 to 3 ms after a 5.5 s hold of the change log's lock ends.
//
// A writer whose commit no drain follows loses no change: its pending rows committed with its
// write, and the next drain of any process moves them, whichever runs first:
//
//   - a live hub's (api's deliveryHub), before its next read of the log, which the rows'
//     notification on ChangesChannel wakes at the writer's commit. Only a process where a page
//     subscribes has one running: a hub starts its listener at its first subscription and stops it
//     when its last one leaves, and drains nothing while no page subscribes;
//   - the Legion facts consumer's, every pending row, after the commit of the pass the same
//     notification wakes (legionfacts' writePass), in the one process that holds its lease;
//   - with no process alive, the next process's boot drain, before it serves (cmd/dispatch's main).
//
// The boot takes no duty lease for this drain.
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
// drainBatch lowest ids, in one transaction of its own (drainOneBatch), and answers how many it
// moved and whether rows may remain: a whole batch moved, so another may be pending behind it.
// DrainPending moves batches while it says so; a caller that answers a request drains with it
// alone, so its answer waits for one batch whatever the backlog, which leaves its own rows pending
// where more than a batch was pending ahead of them.
func DrainPendingBatch(ctx context.Context, pool *store.Pool) (int64, bool, error) {
	moved, err := drainOneBatch(ctx, pool)
	return moved, err == nil && moved == drainBatch, err
}

const drainPendingExists = `select exists (select 1 from delivery_changes_pending)`

func drainOneBatch(ctx context.Context, pool *store.Pool) (int64, error) {
	var pending bool
	if err := pool.QueryRow(ctx, drainPendingExists).Scan(&pending); err != nil {
		return 0, fmt.Errorf("read whether a delivery change is pending: %w", err)
	}
	if !pending {
		return 0, nil
	}
	tx, err := pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldKeys(ChangeLogKey()))
	if err != nil {
		return 0, fmt.Errorf("hold the delivery change log's lock to move the pending changes: %w", err)
	}
	defer tx.Rollback(ctx)
	var moved int64
	if err := tx.QueryRow(ctx, `select delivery_changes_drain($1)`, drainBatch).Scan(&moved); err != nil {
		return 0, fmt.Errorf("move the pending delivery changes into the change log: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit the move of the pending delivery changes: %w", err)
	}
	return moved, nil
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
// recorded, and Seq 0 with no At where the log is empty. It is where a reader's cursor rests once
// it is moved to the log's head (the Legion facts consumer's on its first read and on a lost
// cursor, the delivery live hub's on its first read and on a lost
// one), and the position a hub's recompute reads through. The two are one row of one statement,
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
