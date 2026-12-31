package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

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

const (
	ChangeKindPullRequest  = "pull_request"
	ChangeKindRun          = "run"
	ChangeKindRunJob       = "run_job"
	ChangeKindSessionGroup = "session_group"
	ChangeKindSettings     = "settings"
	ChangeKindIssueFacts   = "issue_facts"
	ChangeKindIssueFilings = "issue_filings"
)

var ChangeKinds = []string{ChangeKindPullRequest, ChangeKindRun, ChangeKindRunJob, ChangeKindSessionGroup, ChangeKindSettings, ChangeKindIssueFacts, ChangeKindIssueFilings}

var PendingChangeKinds = []string{ChangeKindIssueFacts, ChangeKindIssueFilings}

const ChangeRetention = 24 * time.Hour

const ChangesChannel = "delivery_changes"

func queueLockChanges(batch *pgx.Batch, locks *advisorystore.Batch) {
	take := advisorystore.LockDeliveryChangeLog()
	sql, args := take.SQL()
	store.QueueExec(batch, "take the delivery change log's lock", sql, args...)
	locks.Track(batch.QueuedQueries[len(batch.QueuedQueries)-1], take)
}

const drainBatch = 250

const moveBatch = `delivery_changes_drain($1)`

// DrainPending moves every waiting change into the change log, waiting its turn for the log's lock
// for as long as ctx allows. It sends each batch's lock and move together, outside a transaction
// block, so Postgres commits the move and frees the lock without waiting for this process. It queues
// the statements of the lock wait itself, so the registry neither times this take nor records its
// hold. pgx prepares every statement of a pipeline before the first one runs, so before the lift.
// Neither the lock nor the move names a table, so neither waits for a lock there.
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

func DrainPendingBatch(ctx context.Context, pool *store.Pool) (int64, bool, error) {
	moved, err := drainOneBatch(ctx, pool)
	return moved, err == nil && moved == drainBatch, err
}

func drainOneBatch(ctx context.Context, pool *store.Pool) (int64, error) {
	var moved int64
	batch := &pgx.Batch{}
	lock, args := advisorystore.LockDeliveryChangeLog().SQL()
	batch.Queue(advisorystore.SaveStatementTimeout)
	batch.Queue(advisorystore.LiftDefaultStatementTimeout)
	batch.Queue(lock, args...)
	batch.Queue(advisorystore.RestoreStatementTimeout)
	batch.Queue(`select `+moveBatch, drainBatch).QueryRow(func(row pgx.Row) error { return row.Scan(&moved) })
	if err := pool.SendBatch(ctx, batch).Close(); err != nil {
		return 0, fmt.Errorf("move the pending delivery changes into the change log: %w", err)
	}
	return moved, nil
}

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

func OldestChangeSeq(ctx context.Context, q store.Queryer) (int64, error) {
	var seq int64
	err := q.QueryRow(ctx, `select coalesce(min(seq), 0) from delivery_changes`).Scan(&seq)
	return seq, err
}

type ChangeCursor struct {
	Seq    int64
	At     *time.Time
	ReadAt time.Time
}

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

const (
	changePruneBatch = 2000
	changePruneFor   = 30 * time.Second
)

const pruneChangeBatch = `
	with aged as materialized (
		select ctid as place, at from delivery_changes
		where at >= $1 and at < now() - $2::interval
		order by at, seq limit $3 for update nowait
	), pruned as (
		delete from delivery_changes using aged where delivery_changes.ctid = aged.place returning aged.at
	)
	select count(*), max(at) from pruned`

// PruneChanges deletes the changes older than ChangeRetention, the oldest first, in batches that each commit. It begins no
// batch after changePruneFor, and it ends at a batch with a change that another transaction holds. The next call goes on
// there: a prune that went past the held change would leave a gap in the log behind it. Changes of one time go in the
// order of their seq for the same reason, since a batch can end among them.
//
// A batch deletes by ctid, since a join on seq reads the whole table, and it starts where the batch before it ended: the
// index keeps the deleted changes until a vacuum, so a batch that started at the oldest would read them all again.
func PruneChanges(ctx context.Context, pool *store.Pool) (int64, error) {
	return pruneChangesUntil(ctx, pool, changePruneBatch, time.Now().Add(changePruneFor))
}

func pruneChangesUntil(ctx context.Context, pool *store.Pool, batch int64, end time.Time) (int64, error) {
	var total int64
	var from time.Time
	for {
		var pruned int64
		var newest *time.Time
		err := pool.QueryRow(ctx, pruneChangeBatch, from, ChangeRetention, batch).Scan(&pruned, &newest)
		if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			return total, nil
		}
		if err != nil {
			return total, err
		}
		total += pruned
		if pruned < batch || !time.Now().Before(end) {
			return total, nil
		}
		from = *newest
	}
}
