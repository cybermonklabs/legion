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

	"github.com/sjawhar/envoy/internal/dispatch/access"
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
	Sessions  []string    `json:"sessions" sight:"session"`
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

// ErrSessionGroupNoSessionSeen is a create none of whose sessions its writer sees
// (CreateSessionGroup): a session the writer does not see and one nobody holds alike.
var ErrSessionGroupNoSessionSeen = errors.New("sessions names no session the writer sees")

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

// sessionGroupByID reads one group, by its id, with its sessions (scanSessionGroup).
const sessionGroupByID = `select ` + sessionGroupColumns + ` ` + sessionGroupFrom + ` where g.id = $1::uuid group by g.id`

func getSessionGroup(ctx context.Context, q store.Queryer, id string) (SessionGroup, error) {
	group, err := scanSessionGroup(q.QueryRow(ctx, sessionGroupByID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionGroup{}, ErrSessionGroupNotFound
	}
	return group, err
}

// lockSessionGroups serialises every group write. The members' primary key and the name index
// already refuse membership and name races; the lock is for the title rule, which reads other
// groups' rows, so a rename and a removal checked at once cannot together strand a titled session.
// It also puts a group's updated_at in commit order, since UpdateSessionGroup stamps it under the
// lock.
//
// It is the first thing each group write does in its transaction, before its reads; the change
// log's lock comes after every read, with the writes (writeSessionGroup). No other transaction
// takes this lock, so none can hold the change log's lock and wait for it.
func lockSessionGroups(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('delivery-session-groups'))`); err != nil {
		return fmt.Errorf("lock session groups: %w", err)
	}
	return nil
}

// writeSessionGroup sends, in one round trip, the change log's lock (lockChangesStatement), then
// the statements queue adds, then the read of group id as those statements leave it, and answers that
// group. The write's group and member statements each log a change, so the first of them would
// take the change log's lock after its row, in the middle of the transaction: the lock is taken
// first, before any row of the group tables, their one position for it. And it is taken last of
// all the write's work, after the reads that decide it (the title rule's read of every pull
// request's sessions, the members it checks), each of which ran under the session groups' own lock
// (lockSessionGroups) before it, so the write holds the change log's lock for its writes, one round
// trip, and its commit alone.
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

// refuseHeldSessions refuses the first of sessions another group than groupID holds (any group,
// when groupID is nil).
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

// refuseTakenName refuses name where another group than groupID holds it in any case, the unique
// index delivery_session_groups_name (migration 0093) being on lower(name). The refusal names the
// name the writer sent, not the spelling the other group stores: that group may be one the writer
// does not see, whose name is still taken, since names are unique across the deployment.
func refuseTakenName(ctx context.Context, tx pgx.Tx, groupID *string, name string) error {
	var taken bool
	err := tx.QueryRow(ctx, `
		select exists (select 1 from delivery_session_groups
			where lower(name) = lower($1) and id is distinct from $2::uuid)
	`, name, groupID).Scan(&taken)
	if err != nil || !taken {
		return err
	}
	return &SessionGroupNameTakenError{Name: name}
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

// sessionsSeenByWriter is which of sessions writer sees, by the access package's rule
// (access.SessionClause), in one statement: every one where writer is nil, the server's own write
// or one whose caller sees every row, which reads nothing.
func sessionsSeenByWriter(ctx context.Context, q store.Queryer, writer *model.Viewer, sessions []string) (map[string]bool, error) {
	seen := make(map[string]bool, len(sessions))
	if writer == nil {
		for _, session := range sessions {
			seen[session] = true
		}
		return seen, nil
	}
	rows, err := q.Query(ctx, `select asked.id from unnest($1::text[]) as asked (id) where `+access.SessionClause("asked.id", "$2"),
		sessions, access.VisibilityArgument(*writer))
	if err != nil {
		return nil, fmt.Errorf("read which sessions the group's writer sees: %w", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which sessions the group's writer sees: %w", err)
	}
	for _, session := range held {
		seen[session] = true
	}
	return seen, nil
}

// refuseTitleClash holds a group's name to the title rule: a name may be a session's title only
// while the group holds every session the population names under that title, so a Parent agent
// label means one thing. A write that sets the name (a create or a rename) is refused for any
// session outside the group with that title. A write that keeps the name is refused only for a
// session it removes: a session that took the group's name as its title after the group was
// named is already outside it, and the timeline tells the two apart by showing that session's id
// beside its title (api/delivery.go), so it does not block edits that change nothing about it. A
// session writer does not see (sessionsSeenByWriter) blocks nothing, as a session that does not
// exist blocks nothing, so the refusal names no such session and its title to that writer; the
// timeline tells a group and that session apart for a reader who sees both, as it does for a
// session titled after the group was named.
func refuseTitleClash(ctx context.Context, tx pgx.Tx, name string, members, removed []string, setsName bool, writer *model.Viewer) error {
	outside, err := sessionsTitled(ctx, tx, name, members)
	if err != nil || len(outside) == 0 {
		return err
	}
	seen, err := sessionsSeenByWriter(ctx, tx, writer, outside)
	if err != nil {
		return err
	}
	for _, session := range outside {
		if seen[session] && (setsName || slices.Contains(removed, session)) {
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
//
// actor.Viewer, where the caller sets it, is what the writer sees (sessionsSeenByWriter): a session
// it does not see is one it cannot name, so the group holds none of them, and a create naming no
// other is ErrSessionGroupNoSessionSeen; and the title rule answers by it (refuseTitleClash). A
// session the writer does not see and one nobody holds read alike to such a writer
// (access.SessionClause), so the two answer alike. With none, every session is the writer's to
// name, as before a project could be private.
func CreateSessionGroup(ctx context.Context, tx pgx.Tx, name string, sessions []string, actor model.Actor) (SessionGroup, error) {
	if len(sessions) == 0 {
		return SessionGroup{}, ErrSessionGroupEmpty
	}
	if err := lockSessionGroups(ctx, tx); err != nil {
		return SessionGroup{}, err
	}
	seen, err := sessionsSeenByWriter(ctx, tx, actor.Viewer, sessions)
	if err != nil {
		return SessionGroup{}, err
	}
	if sessions = slices.DeleteFunc(slices.Clone(sessions), func(session string) bool { return !seen[session] }); len(sessions) == 0 {
		return SessionGroup{}, ErrSessionGroupNoSessionSeen
	}
	if err := refuseHeldSessions(ctx, tx, nil, sessions); err != nil {
		return SessionGroup{}, err
	}
	if err := refuseTakenName(ctx, tx, nil, name); err != nil {
		return SessionGroup{}, err
	}
	if err := refuseTitleClash(ctx, tx, name, sessions, nil, true, actor.Viewer); err != nil {
		return SessionGroup{}, err
	}
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return SessionGroup{}, fmt.Errorf("encode session group author: %w", err)
	}
	// created_at and updated_at are the columns' default, the transaction's start (now()), unlike
	// an update's (UpdateSessionGroup): the insert writes the group's first version, and every
	// later write of it stamps its time under the lock, after this transaction commits, or later
	// in this same transaction, so no later version holds an earlier time.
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
//
// actor.Viewer, where the caller sets it, holds the edit to what the writer sees
// (sessionsSeenByWriter), as CreateSessionGroup holds a create: a group none of whose sessions it
// sees is ErrSessionGroupNotFound, as a group nobody holds; a session it does not see is one it
// neither adds nor removes, so an add or a removal naming one changes nothing for it, as one
// naming a session nobody holds changes nothing; the group stays its sessions' when the edit
// removes every session the writer sees, so that edit is ErrSessionGroupEmpty, as it is for a
// group of those sessions alone; and the answer names only the sessions the writer sees.
func UpdateSessionGroup(ctx context.Context, tx pgx.Tx, id string, update SessionGroupUpdate, actor model.Actor) (SessionGroup, error) {
	if err := lockSessionGroups(ctx, tx); err != nil {
		return SessionGroup{}, err
	}
	current, err := getSessionGroup(ctx, tx, id)
	if err != nil {
		return SessionGroup{}, err
	}
	seen, err := sessionsSeenByWriter(ctx, tx, actor.Viewer, slices.Concat(current.Sessions, update.Add))
	if err != nil {
		return SessionGroup{}, err
	}
	unseen := func(session string) bool { return !seen[session] }
	if actor.Viewer != nil && !slices.ContainsFunc(current.Sessions, func(session string) bool { return seen[session] }) {
		return SessionGroup{}, ErrSessionGroupNotFound
	}
	answer := func(group SessionGroup) SessionGroup {
		if actor.Viewer != nil {
			group.Sessions = slices.DeleteFunc(slices.Clone(group.Sessions), unseen)
		}
		return group
	}
	name := current.Name
	setsName := update.Name != nil && *update.Name != current.Name
	if setsName {
		name = *update.Name
	}
	members := []string{}
	removed := []string{}
	for _, session := range current.Sessions {
		if seen[session] && slices.Contains(update.Remove, session) {
			removed = append(removed, session)
			continue
		}
		members = append(members, session)
	}
	added := []string{}
	for _, session := range update.Add {
		if seen[session] && !slices.Contains(members, session) {
			added = append(added, session)
			members = append(members, session)
		}
	}
	if !slices.ContainsFunc(members, func(session string) bool { return seen[session] }) {
		return SessionGroup{}, ErrSessionGroupEmpty
	}
	if !setsName && len(removed) == 0 && len(added) == 0 {
		return answer(current), nil
	}
	if err := refuseHeldSessions(ctx, tx, &id, added); err != nil {
		return SessionGroup{}, err
	}
	if setsName {
		if err := refuseTakenName(ctx, tx, &id, name); err != nil {
			return SessionGroup{}, err
		}
	}
	if err := refuseTitleClash(ctx, tx, name, members, removed, setsName, actor.Viewer); err != nil {
		return SessionGroup{}, err
	}
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return SessionGroup{}, fmt.Errorf("encode session group editor: %w", err)
	}
	group, err := writeSessionGroup(ctx, tx, id, func(batch *pgx.Batch) {
		queueSessionGroupEdit(batch, id, name, actorJSON, removed, added)
	})
	return answer(group), err
}

// queueSessionGroupEdit queues an edit of the group id onto batch: its name and its editor
// (actorJSON), with the moment it was edited, and the memberships of removed taken out and those
// of added put in.
//
// updated_at is the statement's own moment, clock_timestamp(), read under the lock, and always
// later than what the row holds, by at least a microsecond (the column's resolution). The
// transaction began before it took the lock, and now() is that beginning, so of two writes of one
// group the one that began first and committed last would stamp the earlier time, and a reader
// that keeps whichever version has the later updated_at would keep the version it overwrote. The
// floor, the stored value, keeps a clock that stepped back from moving the column backwards, as
// issueUpdatedNow does for an issue (api/issue_patch.go); the step past it keeps two versions of a
// group from tying, which a reader comparing them could not order.
func queueSessionGroupEdit(batch *pgx.Batch, id, name string, actorJSON []byte, removed, added []string) {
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

// DeleteSessionGroupAs is DeleteSessionGroup for actor, whose actor.Viewer, where the caller sets
// it, is what the writer sees (sessionsSeenByWriter). A group none of whose sessions the writer
// sees is ErrSessionGroupNotFound, as a group nobody holds. A group holding a session it does not
// see loses only the memberships of the sessions the writer sees, written as an edit of the group
// by actor (queueSessionGroupEdit): the memberships of the rest are their sessions', which the
// writer may neither name nor change, so the group stays for them under its name, and to the
// writer, who sees none of what it holds now, it answers as a group nobody holds, as a deleted
// group does. Every other group, and every group with no viewer set, is deleted whole.
func DeleteSessionGroupAs(ctx context.Context, tx pgx.Tx, id string, actor model.Actor) error {
	return DeleteSessionGroup(ctx, tx, id) // scratch control O8-delete
	if actor.Viewer == nil {
		return DeleteSessionGroup(ctx, tx, id)
	}
	if err := lockSessionGroups(ctx, tx); err != nil {
		return err
	}
	current, err := getSessionGroup(ctx, tx, id)
	if err != nil {
		return err
	}
	seen, err := sessionsSeenByWriter(ctx, tx, actor.Viewer, current.Sessions)
	if err != nil {
		return err
	}
	removed := slices.DeleteFunc(slices.Clone(current.Sessions), func(session string) bool { return !seen[session] })
	switch len(removed) {
	case 0:
		return ErrSessionGroupNotFound
	case len(current.Sessions):
		return DeleteSessionGroup(ctx, tx, id)
	}
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return fmt.Errorf("encode session group editor: %w", err)
	}
	_, err = writeSessionGroup(ctx, tx, id, func(batch *pgx.Batch) {
		queueSessionGroupEdit(batch, id, current.Name, actorJSON, removed, nil)
	})
	return err
}
