package graphcensus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// kept for one release: inbox-roll-catch-up
const readStateDeletesKind = "read_state_deletes"

// kept for one release: inbox-roll-catch-up
const readStateDeletesQueued = `from read_state_deletes_owed q`

// kept for one release: inbox-roll-catch-up
var deletedMarkColumns = map[string]string{
	"user_ask_snooze":             "ask_id",
	"user_agent_thread_dismissed": "message_id",
	"user_agent_reply_read":       "reply_id",
}

// kept for one release: inbox-roll-catch-up
type queuedDelete struct {
	id                                  int64
	table, person, relation, kind, toID string
	seq                                 int64
	deletedAt                           time.Time
}

// Each entry needs its own outer transaction, not a savepoint: a savepoint retains the
// transaction's MARK and class locks. Holding one person's project while waiting for another's
// MARK can deadlock that person's mark write, which holds MARK while waiting for the project.
// Failed or skipped entries must keep the tick's object-pass debt until the queue drains.
//
// kept for one release: inbox-roll-catch-up
func catchUpReadStateDeletes(ctx context.Context, database *store.Store) (int64, bool, error) {
	var taken, after int64
	var failed []error
	for range backfillBatch {
		var id int64
		var claimed bool
		err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			var err error
			id, claimed, err = retractDeletedMark(ctx, tx, after)
			return err
		})
		if err != nil {
			failed = append(failed, fmt.Errorf("catch up a mark an older build deleted the row of, queued after row %d: %w", after, err))
			if id <= after {
				break
			}
			after = id
			continue
		}
		if !claimed {
			break
		}
		after = id
		taken++
	}
	var more bool
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 `+readStateDeletesQueued+`)`).Scan(&more); err != nil {
		failed = append(failed, fmt.Errorf("read whether the queue of the marks an older build deleted holds a row: %w", err))
		more = true
	}
	return taken, more, errors.Join(failed...)
}

// MARK must precede class locks, as it does in the store writers: then the project owner for a
// snooze, or the root message for a dismissal, and no class lock for a reply read. FromPerson
// takes the person's node and tuple repeat key afterwards.
//
// Rechecking under those locks protects a same-value re-mark, which has a new seq. A row an
// older build inserted again stays for the ordinary unmarked-row pass. No event recorded the
// delete, so its retraction uses NoEvent.
//
// kept for one release: inbox-roll-catch-up
func retractDeletedMark(ctx context.Context, tx pgx.Tx, after int64) (int64, bool, error) {
	var queued queuedDelete
	err := tx.QueryRow(ctx, `
		select q.id, q.mark_table, q.person_id, q.relation, q.target_kind, q.target_id, q.mark_seq, q.deleted_at
		`+readStateDeletesQueued+`
		where q.id > $1
		order by q.id
		limit 1
		for update skip locked
	`, after).Scan(&queued.id, &queued.table, &queued.person, &queued.relation, &queued.kind, &queued.toID, &queued.seq, &queued.deletedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return after, false, nil
	}
	if err != nil {
		return after, false, fmt.Errorf("take a queued delete: %w", err)
	}
	column, known := deletedMarkColumns[queued.table]
	if !known {
		return queued.id, false, fmt.Errorf("queued delete %d names %s, no table whose deletes the queue holds", queued.id, queued.table)
	}
	if err := store.LockPersonMarks(ctx, tx, queued.person, store.MarksAlone); err != nil {
		return queued.id, false, err
	}
	switch queued.table {
	case "user_ask_snooze":
		var project *string
		if err := tx.QueryRow(ctx, `
			select coalesce(i.project_key, ar.project_key)
			from asks a
			left join issues i on i.key = a.issue_key
			left join artifacts ar on ar.id = a.artifact_id
			where a.id = $1::uuid
		`, queued.toID).Scan(&project); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return queued.id, false, fmt.Errorf("read the project of ask %s: %w", queued.toID, err)
		}
		if project != nil {
			if err := store.LockOwner(ctx, tx, store.ProjectOwner(*project)); err != nil {
				return queued.id, false, err
			}
		}
	case "user_agent_thread_dismissed":
		if _, err := tx.Exec(ctx, `select 1 from messages where id = $1::uuid for no key update`, queued.toID); err != nil {
			return queued.id, false, fmt.Errorf("lock the Agent thread root %s: %w", queued.toID, err)
		}
	}
	var owed bool
	if err := tx.QueryRow(ctx, `
		select not exists (
			select 1 from `+queued.table+` r
			where r.`+column+` = $2::text::uuid and user_threads_login(r.login) = $1::text
		) and exists (
			select 1 from (
				`+graphstore.CurrentRelationRead(`'`+graphstore.KindPerson+`'`, `$1::text`, `$3::text`, `$4::text`, `$2::text`,
		`t.seq, t.asserted`, `true`)+`
			) newest
			where newest.seq = $5 and newest.asserted
		)
	`, queued.person, queued.toID, queued.relation, queued.kind, queued.seq).Scan(&owed); err != nil {
		return queued.id, false, fmt.Errorf("read whether queued delete %d still owes its retraction: %w", queued.id, err)
	}
	if owed {
		if err := graphstore.FromPerson(ctx, tx, queued.deletedAt, []graphstore.Tuple{{
			FromKind: graphstore.KindPerson, FromID: queued.person, Kind: queued.relation, ToKind: queued.kind, ToID: queued.toID,
			At: queued.deletedAt, Who: model.Actor{Kind: "user", ID: queued.person}, SourceEvent: graphstore.NoEvent, Asserted: false,
		}}); err != nil {
			return queued.id, false, fmt.Errorf("retract the mark queued delete %d ended: %w", queued.id, err)
		}
	}
	if _, err := tx.Exec(ctx, `delete from read_state_deletes_owed where id = $1`, queued.id); err != nil {
		return queued.id, false, fmt.Errorf("take queued delete %d off the queue: %w", queued.id, err)
	}
	return queued.id, true, nil
}
