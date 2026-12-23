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
	return fmt.Sprintf("session %s is already in the group %q; remove it there first", e.Session, e.GroupName)
}

// SessionGroupNameTakenError is a name another group already has, compared without regard to
// case, since the page would show the two as one label.
type SessionGroupNameTakenError struct {
	Name string
}

func (e *SessionGroupNameTakenError) Error() string {
	return fmt.Sprintf("a session group named %q already exists", e.Name)
}

// SessionGroupNameIsTitleError is a group name that is the latest title of a session the group
// does not hold: the page would show that session and the group under one label.
type SessionGroupNameIsTitleError struct {
	Name    string
	Session string
}

func (e *SessionGroupNameIsTitleError) Error() string {
	return fmt.Sprintf("the group name %q is the title of session %s, which is not in the group; add that session to it or choose another name", e.Name, e.Session)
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

func sessionGroupsKey() store.AdvisoryKey {
	const lock = `hashtext('delivery-session-groups')`
	return store.AdvisoryKey{
		What:    "the delivery session groups",
		Session: `select pg_advisory_lock(` + lock + `)`,
		Xact:    `select pg_advisory_xact_lock(` + lock + `)`,
		Unlock:  `select pg_advisory_unlock(` + lock + `)`,
	}
}

var errSessionGroupUnchanged = errors.New("the session group edit changes nothing")

func beginSessionGroupWrite(ctx context.Context, pool *store.Pool, decide func(context.Context, store.Queryer) error) (pgx.Tx, error) {
	return pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldKeys(sessionGroupsKey()).Then(decide))
}

func queueSessionGroupLock(batch *pgx.Batch) {
	key := sessionGroupsKey()
	store.QueueExec(batch, "take the delivery session groups' lock", key.Xact, key.Args...)
}

// sessionGroupWrite is what a session group write's read under the session groups' key decided:
// the statements that write it, and what its title clash refusal (refuseTitleClash) is judged
// on: the group's name, its sessions after the write, those the write removes, and whether it sets
// the name. Session titles and the sessions of pull requests are written without that key, so the
// refusal runs inside the write's transaction, before its statements (sendSessionGroupWrite).
type sessionGroupWrite struct {
	name             string
	members, removed []string
	setsName         bool
	queue            func(*pgx.Batch)
}

func writeSessionGroup(ctx context.Context, pool *store.Pool, id string, decide func(context.Context, store.Queryer) (*sessionGroupWrite, error)) (SessionGroup, error) {
	var write *sessionGroupWrite
	tx, err := beginSessionGroupWrite(ctx, pool, func(ctx context.Context, q store.Queryer) error {
		var err error
		if write, err = decide(ctx, q); err == nil && write == nil {
			return errSessionGroupUnchanged
		}
		return err
	})
	if err != nil {
		return SessionGroup{}, err
	}
	defer tx.Rollback(ctx)
	group, err := sendSessionGroupWrite(ctx, tx, id, write)
	if err != nil {
		return SessionGroup{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SessionGroup{}, err
	}
	return group, nil
}

func sendSessionGroupWrite(ctx context.Context, tx pgx.Tx, id string, write *sessionGroupWrite) (SessionGroup, error) {
	if err := refuseTitleClash(ctx, tx, write.name, write.members, write.removed, write.setsName); err != nil {
		return SessionGroup{}, err
	}
	batch := &pgx.Batch{}
	queueSessionGroupLock(batch)
	write.queue(batch)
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

func refuseHeldSessions(ctx context.Context, q store.Queryer, groupID *string, sessions []string) error {
	if len(sessions) == 0 {
		return nil
	}
	var held SessionInGroupError
	err := q.QueryRow(ctx, `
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

func refuseTakenName(ctx context.Context, q store.Queryer, groupID *string, name string) error {
	var taken string
	err := q.QueryRow(ctx, `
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

func sessionsTitled(ctx context.Context, q store.Queryer, name string, members []string) ([]string, error) {
	sessionIDs, err := ListPopulationSessionIDs(ctx, q)
	if err != nil {
		return nil, err
	}
	titles, err := ResolveSessionTitles(ctx, q, sessionIDs)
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

func refuseTitleClash(ctx context.Context, q store.Queryer, name string, members, removed []string, setsName bool) error {
	outside, err := sessionsTitled(ctx, q, name, members)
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

// CreateSessionGroup writes a new group named name holding sessions, after refusing, under the
// session groups' lock, a session another group holds and a name another group has, and, in its
// transaction, a name that is the title of a session outside the group (writeSessionGroup). name
// is already trimmed and sessions de-duplicated and non-empty. The group's id is drawn here, a
// random UUID as the column's default draws one, so its writes and the read of it go in one round
// trip.
func CreateSessionGroup(ctx context.Context, pool *store.Pool, name string, sessions []string, actor model.Actor) (SessionGroup, error) {
	if len(sessions) == 0 {
		return SessionGroup{}, ErrSessionGroupEmpty
	}
	id := uuid.NewString()
	return writeSessionGroup(ctx, pool, id, func(ctx context.Context, q store.Queryer) (*sessionGroupWrite, error) {
		if err := refuseHeldSessions(ctx, q, nil, sessions); err != nil {
			return nil, err
		}
		if err := refuseTakenName(ctx, q, nil, name); err != nil {
			return nil, err
		}
		actorJSON, err := json.Marshal(actor)
		if err != nil {
			return nil, fmt.Errorf("encode session group author: %w", err)
		}
		// created_at and updated_at are the columns' default, the transaction's start (now()),
		// unlike an update's (UpdateSessionGroup): the insert writes the group's first version, and
		// every later write of it stamps its time under the lock, after this transaction commits,
		// so no later version holds an earlier time.
		return &sessionGroupWrite{name: name, members: sessions, setsName: true, queue: func(batch *pgx.Batch) {
			batch.Queue(`
				insert into delivery_session_groups (id, name, created_by, updated_by) values ($1::uuid, $2, $3, $3)
			`, id, name, actorJSON)
			batch.Queue(`
				insert into delivery_session_group_members (session_id, group_id)
				select unnest($1::text[]), $2::uuid
			`, sessions, id)
		}}, nil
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

// UpdateSessionGroup applies update to the group id, after the same refusals as
// CreateSessionGroup for what it adds and names, and ErrSessionGroupEmpty for an edit that
// removes every session (planSessionGroupUpdate). An edit that changes neither the name nor the
// members writes nothing and answers the group as it stands, whoever sends it: the change trigger
// of delivery_session_groups (migration 0100) logs no update that moves updated_at alone, so
// writing one would leave a live view answering the old updated_at while the read answers the
// new. That decision is a read under the session groups' lock, so such an edit begins no
// transaction.
func UpdateSessionGroup(ctx context.Context, pool *store.Pool, id string, update SessionGroupUpdate, actor model.Actor) (SessionGroup, error) {
	var current SessionGroup
	group, err := writeSessionGroup(ctx, pool, id, func(ctx context.Context, q store.Queryer) (*sessionGroupWrite, error) {
		var write *sessionGroupWrite
		var err error
		current, write, err = planSessionGroupUpdate(ctx, q, id, update, actor)
		return write, err
	})
	if errors.Is(err, errSessionGroupUnchanged) {
		return current, nil
	}
	return group, err
}

// planSessionGroupUpdate reads, through q and under the session groups' lock, the group id as it
// stands and what update changes of it, and answers that group and the write of the change, nil
// where update changes nothing.
func planSessionGroupUpdate(ctx context.Context, q store.Queryer, id string, update SessionGroupUpdate, actor model.Actor) (SessionGroup, *sessionGroupWrite, error) {
	current, err := getSessionGroup(ctx, q, id)
	if err != nil {
		return SessionGroup{}, nil, err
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
		return SessionGroup{}, nil, ErrSessionGroupEmpty
	}
	if !setsName && len(removed) == 0 && len(added) == 0 {
		return current, nil, nil
	}
	if err := refuseHeldSessions(ctx, q, &id, added); err != nil {
		return SessionGroup{}, nil, err
	}
	if setsName {
		if err := refuseTakenName(ctx, q, &id, name); err != nil {
			return SessionGroup{}, nil, err
		}
	}
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return SessionGroup{}, nil, fmt.Errorf("encode session group editor: %w", err)
	}
	return current, &sessionGroupWrite{name: name, members: members, removed: removed, setsName: setsName, queue: func(batch *pgx.Batch) {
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
	}}, nil
}

// DeleteSessionGroup deletes the group id and its memberships, so its sessions show as themselves
// again; ErrSessionGroupNotFound when no group has that id. It reads nothing before its write, so
// it holds the session groups' lock before its transaction begins (beginSessionGroupWrite), and
// sends its delete with that lock before it in one round trip (queueSessionGroupLock), as
// writeSessionGroup sends a write's statements.
func DeleteSessionGroup(ctx context.Context, pool *store.Pool, id string) error {
	tx, err := beginSessionGroupWrite(ctx, pool, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	batch := &pgx.Batch{}
	queueSessionGroupLock(batch)
	batch.Queue(`delete from delivery_session_groups where id = $1::uuid returning id::text`, id).QueryRow(func(row pgx.Row) error {
		err := row.Scan(new(string))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSessionGroupNotFound
		}
		return err
	})
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
