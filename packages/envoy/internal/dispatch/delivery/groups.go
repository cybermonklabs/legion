package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/lonecr"
)

// SessionGroup is one of the Delivery page's session groups (LEGION-682, migration 0093): a
// stable id, a name and the agent sessions it holds. A pull request whose first session is a
// member shows the group as its Parent agent, under ParentAgentValue, instead of the session.
// The contracts package generates DeliverySessionGroup from this Go type
// (packages/contracts/scripts/gen-api.ts).
type SessionGroup struct {
	ID        string      `json:"id"`
	Name      string      `json:"name"`
	Sessions  []string    `json:"sessions"`
	CreatedBy model.Actor `json:"created_by"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedBy model.Actor `json:"updated_by"`
	UpdatedAt time.Time   `json:"updated_at"`
}

// SessionGroupValuePrefix starts the Parent agent value of a group: `group:<id>`. The value names
// the group by its id, so a rename keeps every filter, colour choice and shared link that names
// it; the page shows the group's name.
const SessionGroupValuePrefix = "group:"

func (g SessionGroup) ParentAgentValue() string {
	return SessionGroupValuePrefix + g.ID
}

var ErrSessionGroupNotFound = errors.New("no such session group")

// ErrSessionGroupEmpty is a write that would leave a group holding no session: a group with none
// changes nothing, so it is deleted rather than kept.
var ErrSessionGroupEmpty = errors.New("a session group holds at least one session; delete the group instead")

// SessionInGroupError is a session another group already holds: a session belongs to at most one
// group, so its pull requests have one Parent agent.
type SessionInGroupError struct {
	Session   string
	GroupID   string
	GroupName string
}

func (e *SessionInGroupError) Error() string {
	return fmt.Sprintf("session %s is already in the group %q; remove it there first", lonecr.Diagnostic(e.Session), lonecr.Diagnostic(e.GroupName))
}

// SessionGroupNameTakenError is a name another group already has, compared without regard to
// case, since the page would show the two as one label.
type SessionGroupNameTakenError struct {
	Name string
}

func (e *SessionGroupNameTakenError) Error() string {
	return fmt.Sprintf("a session group named %q already exists", lonecr.Diagnostic(e.Name))
}

// SessionGroupNameIsTitleError is a group name that is the latest title of a session the group
// does not hold: the page would show that session and the group under one label.
type SessionGroupNameIsTitleError struct {
	Name    string
	Session string
}

func (e *SessionGroupNameIsTitleError) Error() string {
	return fmt.Sprintf("the group name %q is the title of session %s, which is not in the group; add that session to it or choose another name", lonecr.Diagnostic(e.Name), lonecr.Diagnostic(e.Session))
}

const sessionGroupColumns = `g.id::text, g.name,
	coalesce(array_agg(m.session_id order by m.session_id) filter (where m.session_id is not null), '{}'),
	g.created_by, g.created_at, g.updated_by, g.updated_at`

const sessionGroupFrom = `from delivery_session_groups g
	left join delivery_session_group_members m on m.group_id = g.id`

func scanSessionGroup(row pgx.Row) (SessionGroup, error) {
	var group SessionGroup
	var createdBy, updatedBy []byte
	if err := row.Scan(&group.ID, &group.Name, &group.Sessions, &createdBy, &group.CreatedAt, &updatedBy, &group.UpdatedAt); err != nil {
		return SessionGroup{}, err
	}
	if err := json.Unmarshal(createdBy, &group.CreatedBy); err != nil {
		return SessionGroup{}, fmt.Errorf("decode session group creator: %w", err)
	}
	if err := json.Unmarshal(updatedBy, &group.UpdatedBy); err != nil {
		return SessionGroup{}, fmt.Errorf("decode session group editor: %w", err)
	}
	return group, nil
}

func ListSessionGroups(ctx context.Context, q store.Queryer) ([]SessionGroup, error) {
	rows, err := q.Query(ctx, `select `+sessionGroupColumns+` `+sessionGroupFrom+`
		group by g.id order by lower(g.name), g.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := []SessionGroup{}
	for rows.Next() {
		group, err := scanSessionGroup(rows)
		if err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}
	return groups, rows.Err()
}

const sessionGroupByID = `select ` + sessionGroupColumns + ` ` + sessionGroupFrom + ` where g.id = $1::uuid group by g.id`

func getSessionGroup(ctx context.Context, q store.Queryer, id string) (SessionGroup, error) {
	group, err := scanSessionGroup(q.QueryRow(ctx, sessionGroupByID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionGroup{}, ErrSessionGroupNotFound
	}
	return group, err
}

func lockSessionGroups(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('delivery-session-groups'))`); err != nil {
		return fmt.Errorf("lock session groups: %w", err)
	}
	return nil
}

func writeSessionGroup(ctx context.Context, tx pgx.Tx, id string, queue func(*pgx.Batch)) (SessionGroup, error) {
	batch := &pgx.Batch{}
	queueLockChanges(batch)
	queue(batch)
	var group SessionGroup
	batch.Queue(sessionGroupByID, id).QueryRow(func(row pgx.Row) error {
		var err error
		group, err = scanSessionGroup(row)
		return err
	})
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return SessionGroup{}, err
	}
	return group, nil
}

func refuseHeldSessions(ctx context.Context, tx pgx.Tx, groupID *string, sessions []string) error {
	if len(sessions) == 0 {
		return nil
	}
	var held SessionInGroupError
	err := tx.QueryRow(ctx, `
		select m.session_id, g.id::text, g.name
		from delivery_session_group_members m
		join delivery_session_groups g on g.id = m.group_id
		where m.session_id = any($1) and g.id is distinct from $2::uuid
		order by m.session_id
		limit 1
	`, sessions, groupID).Scan(&held.Session, &held.GroupID, &held.GroupName)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &held
}

func refuseTakenName(ctx context.Context, tx pgx.Tx, groupID *string, name string) error {
	var taken string
	err := tx.QueryRow(ctx, `
		select name from delivery_session_groups
		where lower(name) = lower($1) and id is distinct from $2::uuid
	`, name, groupID).Scan(&taken)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &SessionGroupNameTakenError{Name: taken}
}

func sessionsTitled(ctx context.Context, tx pgx.Tx, name string, members []string) ([]string, error) {
	sessionIDs, err := ListPopulationSessionIDs(ctx, tx)
	if err != nil {
		return nil, err
	}
	titles, err := ResolveSessionTitles(ctx, tx, sessionIDs)
	if err != nil {
		return nil, err
	}
	outside := []string{}
	for session, title := range titles {
		if strings.EqualFold(title, name) && !slices.Contains(members, session) {
			outside = append(outside, session)
		}
	}
	slices.Sort(outside)
	return outside, nil
}

func refuseTitleClash(ctx context.Context, tx pgx.Tx, name string, members, removed []string, setsName bool) error {
	outside, err := sessionsTitled(ctx, tx, name, members)
	if err != nil {
		return err
	}
	for _, session := range outside {
		if setsName || slices.Contains(removed, session) {
			return &SessionGroupNameIsTitleError{Name: name, Session: session}
		}
	}
	return nil
}

// CreateSessionGroup writes a new group named name holding sessions, in tx, after refusing a
// session another group holds, a name another group has, and a name that is the title of a
// session outside the group. name is already trimmed and sessions de-duplicated and non-empty.
// The group's id is drawn here, a random UUID as the column's default draws one, so its writes and
// the read of it go in one round trip (writeSessionGroup).
func CreateSessionGroup(ctx context.Context, tx pgx.Tx, name string, sessions []string, actor model.Actor) (SessionGroup, error) {
	if len(sessions) == 0 {
		return SessionGroup{}, ErrSessionGroupEmpty
	}
	if err := lockSessionGroups(ctx, tx); err != nil {
		return SessionGroup{}, err
	}
	if err := refuseHeldSessions(ctx, tx, nil, sessions); err != nil {
		return SessionGroup{}, err
	}
	if err := refuseTakenName(ctx, tx, nil, name); err != nil {
		return SessionGroup{}, err
	}
	if err := refuseTitleClash(ctx, tx, name, sessions, nil, true); err != nil {
		return SessionGroup{}, err
	}
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return SessionGroup{}, fmt.Errorf("encode session group author: %w", err)
	}
	id := uuid.NewString()
	return writeSessionGroup(ctx, tx, id, func(batch *pgx.Batch) {
		batch.Queue(`
			insert into delivery_session_groups (id, name, created_by, updated_by) values ($1::uuid, $2, $3, $3)
		`, id, name, actorJSON)
		batch.Queue(`
			insert into delivery_session_group_members (session_id, group_id)
			select unnest($1::text[]), $2::uuid
		`, sessions, id)
	})
}

// SessionGroupUpdate is one edit of a group: a new name, sessions to add and sessions to remove,
// each optional. Adding a session the group holds, or removing one it does not, changes nothing,
// and neither does naming the group's own name.
type SessionGroupUpdate struct {
	Name   *string
	Add    []string
	Remove []string
}

// UpdateSessionGroup applies update to the group id in tx, after the same refusals as
// CreateSessionGroup for what it adds and names, and ErrSessionGroupEmpty for an edit that
// removes every session. An edit that changes neither the name nor the members writes nothing and
// answers the group as it stands, whoever sends it: the change trigger of delivery_session_groups
// (migration 0100) logs no update that moves updated_at alone, so writing one would leave a live
// view answering the old updated_at while the read answers the new. That decision is a read under
// the session groups' lock, so such an edit never takes the change log's lock.
func UpdateSessionGroup(ctx context.Context, tx pgx.Tx, id string, update SessionGroupUpdate, actor model.Actor) (SessionGroup, error) {
	if err := lockSessionGroups(ctx, tx); err != nil {
		return SessionGroup{}, err
	}
	current, err := getSessionGroup(ctx, tx, id)
	if err != nil {
		return SessionGroup{}, err
	}
	name := current.Name
	setsName := update.Name != nil && *update.Name != current.Name
	if setsName {
		name = *update.Name
	}
	members := []string{}
	removed := []string{}
	for _, session := range current.Sessions {
		if slices.Contains(update.Remove, session) {
			removed = append(removed, session)
			continue
		}
		members = append(members, session)
	}
	added := []string{}
	for _, session := range update.Add {
		if !slices.Contains(members, session) {
			added = append(added, session)
			members = append(members, session)
		}
	}
	if len(members) == 0 {
		return SessionGroup{}, ErrSessionGroupEmpty
	}
	if !setsName && len(removed) == 0 && len(added) == 0 {
		return current, nil
	}
	if err := refuseHeldSessions(ctx, tx, &id, added); err != nil {
		return SessionGroup{}, err
	}
	if setsName {
		if err := refuseTakenName(ctx, tx, &id, name); err != nil {
			return SessionGroup{}, err
		}
	}
	if err := refuseTitleClash(ctx, tx, name, members, removed, setsName); err != nil {
		return SessionGroup{}, err
	}
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return SessionGroup{}, fmt.Errorf("encode session group editor: %w", err)
	}
	return writeSessionGroup(ctx, tx, id, func(batch *pgx.Batch) {
		batch.Queue(`
			update delivery_session_groups
			set name = $2, updated_by = $3,
				updated_at = greatest(updated_at + interval '1 microsecond', clock_timestamp())
			where id = $1::uuid
		`, id, name, actorJSON)
		if len(removed) > 0 {
			batch.Queue(`
				delete from delivery_session_group_members where group_id = $1::uuid and session_id = any($2)
			`, id, removed)
		}
		if len(added) > 0 {
			batch.Queue(`
				insert into delivery_session_group_members (session_id, group_id)
				select unnest($2::text[]), $1::uuid
			`, id, added)
		}
	})
}

// DeleteSessionGroup deletes the group id and its memberships in tx, so its sessions show as
// themselves again; ErrSessionGroupNotFound when no group has that id. Its delete is sent with the
// change log's lock before it in one round trip, as writeSessionGroup sends a write's statements.
func DeleteSessionGroup(ctx context.Context, tx pgx.Tx, id string) error {
	if err := lockSessionGroups(ctx, tx); err != nil {
		return err
	}
	batch := &pgx.Batch{}
	queueLockChanges(batch)
	batch.Queue(`delete from delivery_session_groups where id = $1::uuid returning id::text`, id).QueryRow(func(row pgx.Row) error {
		err := row.Scan(new(string))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSessionGroupNotFound
		}
		return err
	})
	return tx.SendBatch(ctx, batch).Close()
}
