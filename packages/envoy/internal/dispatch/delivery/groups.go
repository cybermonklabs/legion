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
// Mirrors packages/contracts/src/dispatch-api.ts's DeliverySessionGroup exactly.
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

// Querier is what a read in this package needs of its connection: the pool, or a transaction
// already open on it, which a group write's checks run inside (store.Pool refuses a second
// connection to a caller holding one).
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

var ErrSessionGroupNotFound = errors.New("no such session group")

// ErrSessionGroupEmpty is a write that would leave a group holding no session: a group with none
// changes nothing, so it is deleted rather than kept.
var ErrSessionGroupEmpty = errors.New("a session group holds at least one session; delete the group instead")

// ErrSessionGroupHoldsUnseen is a write of a group that holds a session the writer may not see. A
// group belongs to no project, but its memberships are rows of its sessions: deleting the group, or
// changing it, would delete or change the membership of a session the writer may not see, which no
// write of a reader may do. So the write is refused, and only a writer who sees every member writes
// the group (refuseUnseenMembers).
var ErrSessionGroupHoldsUnseen = errors.New("the session group holds a session you may not see, so only someone who sees every session it holds may change or delete it")

// ErrSessionHidden is a group write whose answer depends on the rows of its own actor's session
// where that session is a session the claimed-session gate hides (store.ClaimedSessionHidden): a
// write that adds, removes or tests that session as a member, or whose title rule reads its title.
// The write changes nothing, and the API answers it as a hidden object, 404 NOT_FOUND, so a caller
// who knows the session's id learns none of its groups and none of its title.
var ErrSessionHidden = errors.New("not found")

// writeActor is the actor a group write's route accepted, with store.ClaimedSessionHidden asked
// of it at most once in the write's transaction, before the first owner section keyed on its
// session: the reads of its membership and its title (refuseHeldSessions, holdsActor,
// refuseUnseenMembers, sessionsTitled), which every write of that membership (insertMembers,
// deleteMembers) follows.
type writeActor struct {
	model.Actor
	tested, hidden bool
}

// refuseHidden answers ErrSessionHidden where the actor's session is hidden from the request's
// viewer (store.ClaimedSessionHidden), and nil otherwise.
func (a *writeActor) refuseHidden(ctx context.Context, tx pgx.Tx) error {
	if !a.tested {
		hidden, err := store.ClaimedSessionHidden(ctx, tx, a.Actor)
		if err != nil {
			return err
		}
		a.tested, a.hidden = true, hidden
	}
	if a.hidden {
		return ErrSessionHidden
	}
	return nil
}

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

func ListSessionGroups(ctx context.Context, q Querier) ([]SessionGroup, error) {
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

func getSessionGroup(ctx context.Context, q Querier, id string) (SessionGroup, error) {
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
func writeSessionGroup(ctx context.Context, tx pgx.Tx, id string, queue func(*store.WriteBatch)) (SessionGroup, error) {
	var batch store.WriteBatch
	queueLockChanges(&batch)
	queue(&batch)
	var group SessionGroup
	batch.Queue("", sessionGroupByID, id).QueryRow(func(row pgx.Row) error {
		var err error
		group, err = scanSessionGroup(row)
		return err
	})
	if err := batch.Send(ctx, tx); err != nil {
		return SessionGroup{}, err
	}
	return group, nil
}

// refuseHeldSessions refuses the first of sessions another group than groupID holds (any group,
// when groupID is nil), in session order.
//
// The membership of the write's own actor - the session its route accepted, which puts itself in
// a group - is read as the owner (store.AsOwner), and every other session's under the request
// role: a session a shared-token request names in its body is seen by no viewer but its own while
// a project is private (access.SessionClause), so its own request reads no membership of it, and
// insertMembers, which writes that membership as the owner, would meet the members' primary key
// (23505) where this refusal is owed. What the owner's read answers is the refusal itself: the
// group that holds the actor's own session. A session the request only claims that is tied to a
// project the viewer does not see is read nothing of: the write answers ErrSessionHidden
// (writeActor.refuseHidden) before the read.
func refuseHeldSessions(ctx context.Context, tx pgx.Tx, groupID *string, sessions []string, actor *writeActor) error {
	if len(sessions) == 0 {
		return nil
	}
	held := func(tx pgx.Tx, sessions []string) (*SessionInGroupError, error) {
		var found SessionInGroupError
		err := tx.QueryRow(ctx, `
			select m.session_id, g.id::text, g.name
			from delivery_session_group_members m
			join delivery_session_groups g on g.id = m.group_id
			where m.session_id = any($1) and g.id is distinct from $2::uuid
			order by m.session_id
			limit 1
		`, sessions, groupID).Scan(&found.Session, &found.GroupID, &found.GroupName)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return &found, nil
	}
	own, others := actorMembership(sessions, actor.Actor)
	var first *SessionInGroupError
	if len(others) > 0 {
		found, err := held(tx, others)
		if err != nil {
			return err
		}
		first = found
	}
	if own != "" {
		if err := actor.refuseHidden(ctx, tx); err != nil {
			return err
		}
		var found *SessionInGroupError
		if err := store.AsOwner(ctx, tx, store.OwnerGroupMembershipRead, func(tx pgx.Tx) (err error) {
			found, err = held(tx, []string{own})
			return err
		}); err != nil {
			return err
		}
		if found != nil && (first == nil || found.Session < first.Session) {
			first = found
		}
	}
	if first == nil {
		return nil
	}
	return first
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

// sessionsTitled is every session the population names whose title is name and that members does
// not hold, sorted. The population and the titles are read under the request role, as the Delivery
// page reads them, but for the title of the write's own actor where the population names its
// session (actorTitle): session_titles' policy is that session's visibility, which hides its own
// title from its own request while a project is private, as it hides its own membership
// (holdsActor), and the title rule would then pass a group named that title which leaves it out.
// Where that session is one the request only claims, tied to a project the viewer does not see,
// its title is not read: the write answers ErrSessionHidden (writeActor.refuseHidden), whatever the
// title is.
func sessionsTitled(ctx context.Context, tx pgx.Tx, name string, members []string, actor *writeActor) ([]string, error) {
	sessionIDs, err := ListPopulationSessionIDs(ctx, tx)
	if err != nil {
		return nil, err
	}
	titles, err := ResolveSessionTitles(ctx, tx, sessionIDs)
	if err != nil {
		return nil, err
	}
	if _, read := titles[actor.ID]; actor.Kind == "session" && !read && slices.Contains(sessionIDs, actor.ID) {
		if err := actor.refuseHidden(ctx, tx); err != nil {
			return nil, err
		}
		title, found, err := actorTitle(ctx, tx, actor.Actor)
		if err != nil {
			return nil, err
		}
		if found {
			titles[actor.ID] = title
		}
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

// actorTitle is the stored title of the session of the write's own actor, and whether it has
// one, read as the owner (store.AsOwner) by that session's id alone, for the reason
// sessionsTitled gives: it reads that one row of session_titles and no other session's.
func actorTitle(ctx context.Context, tx pgx.Tx, actor model.Actor) (title string, found bool, err error) {
	err = store.AsOwner(ctx, tx, store.OwnerActorSessionTitle, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `select title from session_titles where session_id = $1`, actor.ID).Scan(&title)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		found = err == nil
		return err
	})
	return title, found, err
}

// refuseTitleClash holds a group's name to the title rule: a name may be a session's title only
// while the group holds every session the population names under that title, so a Parent agent
// label means one thing. A write that sets the name (a create or a rename) is refused for any
// session outside the group with that title. A write that keeps the name is refused only for a
// session it removes: a session that took the group's name as its title after the group was
// named is already outside it, and the timeline tells the two apart by showing that session's id
// beside its title (api/delivery.go), so it does not block edits that change nothing about it.
func refuseTitleClash(ctx context.Context, tx pgx.Tx, name string, members, removed []string, setsName bool, actor *writeActor) error {
	outside, err := sessionsTitled(ctx, tx, name, members, actor)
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
// the read of it go in one round trip (writeSessionGroup). A create that names its own actor's
// session among sessions, or whose title rule reads that session's title, answers
// ErrSessionHidden and writes nothing where that session is one the request only claims, tied to
// a project the viewer does not see; any other create by such a session writes as before.
func CreateSessionGroup(ctx context.Context, tx pgx.Tx, name string, sessions []string, actor model.Actor) (SessionGroup, error) {
	writer := &writeActor{Actor: actor}
	if len(sessions) == 0 {
		return SessionGroup{}, ErrSessionGroupEmpty
	}
	if err := lockSessionGroups(ctx, tx); err != nil {
		return SessionGroup{}, err
	}
	if err := refuseHeldSessions(ctx, tx, nil, sessions, writer); err != nil {
		return SessionGroup{}, err
	}
	if err := refuseTakenName(ctx, tx, nil, name); err != nil {
		return SessionGroup{}, err
	}
	if err := refuseTitleClash(ctx, tx, name, sessions, nil, true, writer); err != nil {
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
	return writeSessionGroup(ctx, tx, id, func(batch *store.WriteBatch) {
		batch.Queue("", `
			insert into delivery_session_groups (id, name, created_by, updated_by) values ($1::uuid, $2, $3, $3)
		`, id, name, actorJSON)
		insertMembers(batch, id, sessions, actor)
	})
}

// insertMembers queues the memberships of sessions in the group id on batch. The membership of the
// write's own actor - the session its route accepted, which puts itself in a group - is its own
// record of its own write, whose ends are that session and the group the same transaction writes,
// so it is written as the owner (store.QueueAsOwner): a session a shared-token request names in its
// body is seen by no viewer but its own while a project is private (access.SessionClause), and
// delivery_session_group_members' policy refuses its row to its own request. Every other member is
// a session the caller names, which the policy judges as it reads, under the request role: a
// member the caller does not see stays refused. No statement returns a row the request reads.
func insertMembers(batch *store.WriteBatch, id string, sessions []string, actor model.Actor) {
	const insert = `
		insert into delivery_session_group_members (session_id, group_id)
		select unnest($1::text[]), $2::uuid`
	own, others := actorMembership(sessions, actor)
	if len(others) > 0 {
		batch.Queue("", insert, others, id)
	}
	if own != "" {
		store.QueueAsOwner(batch, store.OwnerGroupMembership, func(b *store.WriteBatch) {
			b.Queue("", insert, []string{own}, id)
		})
	}
}

// deleteMembers queues taking the memberships of sessions out of the group id on batch, the
// write's own actor's as the owner and every other under the request role, as insertMembers writes
// them.
func deleteMembers(batch *store.WriteBatch, id string, sessions []string, actor model.Actor) {
	const remove = `delete from delivery_session_group_members where group_id = $1::uuid and session_id = any($2)`
	own, others := actorMembership(sessions, actor)
	if len(others) > 0 {
		batch.Queue("", remove, id, others)
	}
	if own != "" {
		store.QueueAsOwner(batch, store.OwnerGroupMembership, func(b *store.WriteBatch) {
			b.Queue("", remove, id, []string{own})
		})
	}
}

// actorMembership parts sessions between own, the session of actor where the write's own actor is
// a session that sessions names, "" otherwise, and others, the rest in their order.
func actorMembership(sessions []string, actor model.Actor) (own string, others []string) {
	if actor.Kind != "session" || !slices.Contains(sessions, actor.ID) {
		return "", sessions
	}
	others = make([]string, 0, len(sessions)-1)
	for _, session := range sessions {
		if session != actor.ID {
			others = append(others, session)
		}
	}
	return actor.ID, others
}

// refuseUnseenMembers answers ErrSessionGroupHoldsUnseen where the group id holds a session that
// seen, the group's members as the request role reads them, does not name, the session of the
// write's own actor aside: that one membership its own request reads as the owner alone
// (holdsActor), so it is no unseen member, and an edit decides on it there. The members are read
// as the owner (store.AsOwner), since the request role reads only those its viewer sees. Where
// the actor's session is one the request only claims, tied to a project the viewer does not see,
// it answers ErrSessionHidden (writeActor.refuseHidden) and reads nothing: leaving that session
// aside would tell the caller whether the group holds it.
func refuseUnseenMembers(ctx context.Context, tx pgx.Tx, id string, seen []string, actor *writeActor) error {
	actorID := ""
	if actor.Kind == "session" {
		if err := actor.refuseHidden(ctx, tx); err != nil {
			return err
		}
		actorID = actor.ID
	}
	var unseen bool
	if err := store.AsOwner(ctx, tx, store.OwnerGroupMembershipRead, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			select exists (
				select from delivery_session_group_members
				where group_id = $1::uuid and not (session_id = any($2)) and ($3 = '' or session_id <> $3)
			)
		`, id, seen, actorID).Scan(&unseen)
	}); err != nil {
		return err
	}
	if unseen {
		return ErrSessionGroupHoldsUnseen
	}
	return nil
}

// holdsActor reports whether the group id holds the session of the write's own actor, read as the
// owner (store.AsOwner) for the reason insertMembers writes that membership as the owner: while a
// project is private its own request reads no membership of a session no viewer but its own sees.
// A write whose actor is no session reads nothing, and one whose actor's session the request only
// claims and is tied to a project the viewer does not see answers ErrSessionHidden
// (writeActor.refuseHidden) and reads nothing.
func holdsActor(ctx context.Context, tx pgx.Tx, id string, actor *writeActor) (bool, error) {
	if actor.Kind != "session" {
		return false, nil
	}
	if err := actor.refuseHidden(ctx, tx); err != nil {
		return false, err
	}
	var held bool
	err := store.AsOwner(ctx, tx, store.OwnerGroupMembershipRead, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			select exists (select from delivery_session_group_members where group_id = $1::uuid and session_id = $2)
		`, id, actor.ID).Scan(&held)
	})
	return held, err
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
// CreateSessionGroup for what it adds and names, ErrSessionGroupHoldsUnseen for a group that holds
// a session the writer may not see (refuseUnseenMembers), whatever the edit, and
// ErrSessionGroupEmpty for an edit that removes every session. An edit that changes neither the
// name nor the members writes nothing and answers the group as it stands: the change trigger of
// delivery_session_groups (migration 0100) logs no update that moves updated_at alone, so writing
// one would leave a live view answering the old updated_at while the read answers the new. That
// decision is a read under the session groups' lock, so such an edit never takes the change log's
// lock.
//
// The sessions it decides on are the group's members as the request role reads them and, where
// the group holds it, the session of the write's own actor (holdsActor), which that read leaves
// out while its viewer does not see it: so a session takes itself out of a group, a group that
// holds only that session is not empty, and adding itself again changes nothing. The group it
// answers is read under the request role, as every read of a group is. Every edit by a session
// the request only claims that is tied to a project the viewer does not see answers
// ErrSessionHidden and writes nothing, since what it decides depends on that session's membership.
func UpdateSessionGroup(ctx context.Context, tx pgx.Tx, id string, update SessionGroupUpdate, actor model.Actor) (SessionGroup, error) {
	writer := &writeActor{Actor: actor}
	if err := lockSessionGroups(ctx, tx); err != nil {
		return SessionGroup{}, err
	}
	current, err := getSessionGroup(ctx, tx, id)
	if err != nil {
		return SessionGroup{}, err
	}
	own, err := holdsActor(ctx, tx, id, writer)
	if err != nil {
		return SessionGroup{}, err
	}
	if err := refuseUnseenMembers(ctx, tx, id, current.Sessions, writer); err != nil {
		return SessionGroup{}, err
	}
	held := current.Sessions
	if own && !slices.Contains(held, actor.ID) {
		held = append(slices.Clone(held), actor.ID)
		slices.Sort(held)
	}
	name := current.Name
	setsName := update.Name != nil && *update.Name != current.Name
	if setsName {
		name = *update.Name
	}
	members := []string{}
	removed := []string{}
	for _, session := range held {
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
	if err := refuseHeldSessions(ctx, tx, &id, added, writer); err != nil {
		return SessionGroup{}, err
	}
	if setsName {
		if err := refuseTakenName(ctx, tx, &id, name); err != nil {
			return SessionGroup{}, err
		}
	}
	if err := refuseTitleClash(ctx, tx, name, members, removed, setsName, writer); err != nil {
		return SessionGroup{}, err
	}
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return SessionGroup{}, fmt.Errorf("encode session group editor: %w", err)
	}
	// updated_at is the statement's own moment, clock_timestamp(), read under the lock, and always
	// later than what the row holds, by at least a microsecond (the column's resolution). The
	// transaction began before it took the lock, and now() is that beginning, so of two writes of
	// one group the one that began first and committed last would stamp the earlier time, and a
	// reader that keeps whichever version has the later updated_at would keep the version it
	// overwrote. The floor, the stored value, keeps a clock that stepped back from moving the
	// column backwards, as issueUpdatedNow does for an issue (api/issue_patch.go); the step past it
	// keeps two versions of a group from tying, which a reader comparing them could not order.
	return writeSessionGroup(ctx, tx, id, func(batch *store.WriteBatch) {
		batch.Queue("", `
			update delivery_session_groups
			set name = $2, updated_by = $3,
				updated_at = greatest(updated_at + interval '1 microsecond', clock_timestamp())
			where id = $1::uuid
		`, id, name, actorJSON)
		if len(removed) > 0 {
			deleteMembers(batch, id, removed, actor)
		}
		if len(added) > 0 {
			insertMembers(batch, id, added, actor)
		}
	})
}

// DeleteSessionGroup deletes the group id and its memberships in tx, so its sessions show as
// themselves again; ErrSessionGroupNotFound when no group the request role reads has that id, and
// ErrSessionGroupHoldsUnseen when the group holds a session the writer may not see
// (refuseUnseenMembers), whose membership the delete would take with it. A delete by a session
// the request only claims that is tied to a project the viewer does not see answers
// ErrSessionHidden and deletes nothing, as an edit by it does. Its delete is sent with the change
// log's lock before it in one round trip, as writeSessionGroup sends a write's statements.
func DeleteSessionGroup(ctx context.Context, tx pgx.Tx, id string, actor model.Actor) error {
	writer := &writeActor{Actor: actor}
	if err := lockSessionGroups(ctx, tx); err != nil {
		return err
	}
	current, err := getSessionGroup(ctx, tx, id)
	if err != nil {
		return err
	}
	if err := refuseUnseenMembers(ctx, tx, id, current.Sessions, writer); err != nil {
		return err
	}
	var batch store.WriteBatch
	queueLockChanges(&batch)
	batch.Queue("", `delete from delivery_session_groups where id = $1::uuid returning id::text`, id).QueryRow(func(row pgx.Row) error {
		err := row.Scan(new(string))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSessionGroupNotFound
		}
		return err
	})
	return batch.Send(ctx, tx)
}
