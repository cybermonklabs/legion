package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

const drainBatch = 250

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
	if err := pool.QueryRow(ctx, `select delivery_changes_drain($1)`, drainBatch).Scan(&moved); err != nil {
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

// ChangesHeadForViewer reads both the real log head and the newest delivery_changes row visible to
// viewer under delivery_changes's canonical target predicate in one statement.
func ChangesHeadForViewer(ctx context.Context, q store.Queryer, viewer model.Viewer) (realHead, visibleHead ChangeCursor, err error) {
	predicate, err := store.RowSecurityTargetPredicate(store.RowSecurityClasses, "delivery_changes", "dc", store.RowSecurityViewer{
		Projects: "$1", Open: "$2", Parties: "$3",
	})
	if err != nil {
		return ChangeCursor{}, ChangeCursor{}, err
	}
	sees := viewer.Sees
	if sees == nil {
		sees = []string{}
	}
	parties := []string{}
	if viewer.Person != "" {
		parties = append(parties, "person:"+model.CanonicalLogin(viewer.Person))
	}
	var realSeq int64
	var visSeq *int64
	var visAt *time.Time
	err = q.QueryRow(ctx, `
		select
			coalesce((select seq from delivery_changes order by seq desc limit 1), 0),
			vis.seq,
			vis.at
		from (values (0)) one
		left join lateral (
			select dc.seq, dc.at
			from delivery_changes dc
			where `+predicate+`
			order by dc.seq desc
			limit 1
		) vis on true
	`, sees, viewer.Open, parties).Scan(&realSeq, &visSeq, &visAt)
	if err != nil {
		return ChangeCursor{}, ChangeCursor{}, err
	}
	realHead = ChangeCursor{Seq: realSeq}
	if visSeq != nil {
		visibleHead = ChangeCursor{Seq: *visSeq, At: visAt}
	}
	return realHead, visibleHead, nil
}

const (
	changePruneBatch = 2000
	changePruneFor   = 30 * time.Second
)

// A join on seq instead of ctid reads the whole table for each batch.
const pruneChangeBatch = `
	with aged as materialized (
		select ctid as place, at from delivery_changes
		where at >= $1 and at < now() - $2::interval
		order by at limit $3 for update skip locked
	), pruned as (
		delete from delivery_changes using aged where delivery_changes.ctid = aged.place returning aged.at
	)
	select count(*), max(at) from pruned`

// PruneChanges deletes the changes older than ChangeRetention, the oldest first, in batches that each commit. It stops
// after changePruneFor and leaves the rest, as it leaves a change that another transaction holds, to the next call.
func PruneChanges(ctx context.Context, pool *store.Pool) (int64, error) {
	return pruneChangesUntil(ctx, pool, changePruneBatch, time.Now().Add(changePruneFor))
}

func pruneChangesUntil(ctx context.Context, pool *store.Pool, batch int64, end time.Time) (int64, error) {
	var total int64
	// The index keeps the deleted changes until a vacuum, so a batch that started at the oldest would read them all again.
	var from time.Time
	for {
		var pruned int64
		var newest *time.Time
		if err := pool.QueryRow(ctx, pruneChangeBatch, from, ChangeRetention, batch).Scan(&pruned, &newest); err != nil {
			return total, err
		}
		total += pruned
		if pruned < batch || !time.Now().Before(end) {
			return total, nil
		}
		from = *newest
	}
}
