package deliverystore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type SessionGroupRecord struct {
	ID, Name  string
	Sessions  []string
	CreatedBy json.RawMessage
	CreatedAt time.Time
	UpdatedBy json.RawMessage
	UpdatedAt time.Time
}

type HeldSession struct{ Session, GroupID, GroupName string }

const sessionGroupColumns = `g.id::text, g.name, coalesce(array_agg(m.session_id order by m.session_id) filter (where m.session_id is not null), '{}'), g.created_by, g.created_at, g.updated_by, g.updated_at`
const sessionGroupFrom = `from delivery_session_groups g left join delivery_session_group_members m on m.group_id = g.id`

var sessionGroups = store.NewStatement("delivery.sessionGroups", `select `+sessionGroupColumns+` `+sessionGroupFrom+` group by g.id order by lower(g.name), g.id`, store.Read)
var sessionGroup = store.NewStatement("delivery.sessionGroup", `select `+sessionGroupColumns+` `+sessionGroupFrom+` where g.id = $1::uuid group by g.id`, store.Read)
var lockSessionGroups = store.NewStatement("delivery.lockSessionGroups", `select pg_advisory_xact_lock(hashtext('delivery-session-groups'))`, store.Lock)
var heldSession = store.NewStatement("delivery.heldSession", `select m.session_id, g.id::text, g.name from delivery_session_group_members m join delivery_session_groups g on m.group_id = g.id where m.session_id = any($1) and g.id is distinct from $2::uuid order by m.session_id limit 1`, store.Read)
var takenGroupName = store.NewStatement("delivery.takenGroupName", `select name from delivery_session_groups where lower(name) = lower($1) and id is distinct from $2::uuid`, store.Read)
var createSessionGroup = store.NewStatement("delivery.createSessionGroup", `insert into delivery_session_groups (id, name, created_by, updated_by) values ($1::uuid, $2, $3, $3)`, store.Write)
var addGroupMembers = store.NewStatement("delivery.addGroupMembers", `insert into delivery_session_group_members (session_id, group_id) select unnest($2::text[]), $1::uuid`, store.Write)
var updateSessionGroup = store.NewStatement("delivery.updateSessionGroup", `update delivery_session_groups set name = $2, updated_by = $3, updated_at = greatest(updated_at + interval '1 microsecond', clock_timestamp()) where id = $1::uuid`, store.Write)
var removeGroupMembers = store.NewStatement("delivery.removeGroupMembers", `delete from delivery_session_group_members where group_id = $1::uuid and session_id = any($2)`, store.Write)
var deleteSessionGroup = store.NewStatement("delivery.deleteSessionGroup", `delete from delivery_session_groups where id = $1::uuid returning id::text`, store.Write)

func scanSessionGroup(row pgx.Row) (SessionGroupRecord, error) {
	var g SessionGroupRecord
	err := row.Scan(&g.ID, &g.Name, &g.Sessions, &g.CreatedBy, &g.CreatedAt, &g.UpdatedBy, &g.UpdatedAt)
	return g, err
}
func ListSessionGroups(ctx context.Context, db store.Queryer) ([]SessionGroupRecord, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]SessionGroupRecord, error) {
		rows, err := sessionGroups.Query(ctx, tx)
		if err != nil {
			return nil, err
		}
		groups, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SessionGroupRecord, error) { return scanSessionGroup(row) })
		if groups == nil && err == nil {
			groups = []SessionGroupRecord{}
		}
		return groups, err
	})
}
func SessionGroup(ctx context.Context, tx pgx.Tx, id string) (SessionGroupRecord, error) {
	return scanSessionGroup(sessionGroup.QueryRow(ctx, tx, id))
}
func LockSessionGroups(ctx context.Context, tx pgx.Tx) error {
	if err := lockSessionGroups.ExecLockWait(ctx, tx); err != nil {
		return fmt.Errorf("lock session groups: %w", err)
	}
	return nil
}
func HeldGroupSession(ctx context.Context, tx pgx.Tx, groupID *string, sessions []string) (HeldSession, bool, error) {
	if len(sessions) == 0 {
		return HeldSession{}, false, nil
	}
	var held HeldSession
	err := heldSession.QueryRow(ctx, tx, sessions, groupID).Scan(&held.Session, &held.GroupID, &held.GroupName)
	if errors.Is(err, pgx.ErrNoRows) {
		return HeldSession{}, false, nil
	}
	return held, err == nil, err
}
func TakenGroupName(ctx context.Context, tx pgx.Tx, groupID *string, name string) (string, bool, error) {
	var taken string
	err := takenGroupName.QueryRow(ctx, tx, name, groupID).Scan(&taken)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return taken, err == nil, err
}
func WriteSessionGroup(ctx context.Context, tx pgx.Tx, id, name string, actor json.RawMessage, created bool, added, removed []string) (SessionGroupRecord, error) {
	var batch store.Batch
	QueueLockChanges(&batch)
	if created {
		batch.Queue(createSessionGroup, id, name, actor)
	} else {
		batch.Queue(updateSessionGroup, id, name, actor)
	}
	if len(removed) > 0 {
		batch.Queue(removeGroupMembers, id, removed)
	}
	if len(added) > 0 {
		batch.Queue(addGroupMembers, id, added)
	}
	var group SessionGroupRecord
	batch.Queue(sessionGroup, id).QueryRow(func(row pgx.Row) error { var err error; group, err = scanSessionGroup(row); return err })
	if err := batch.Send(ctx, tx).Close(); err != nil {
		return SessionGroupRecord{}, err
	}
	return group, nil
}
func DeleteSessionGroup(ctx context.Context, tx pgx.Tx, id string) error {
	var batch store.Batch
	QueueLockChanges(&batch)
	batch.Queue(deleteSessionGroup, id).QueryRow(func(row pgx.Row) error { return row.Scan(new(string)) })
	return batch.Send(ctx, tx).Close()
}
