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

// sessionGroupByID reads one group, by its id, with its sessions (scanSessionGroup).
const sessionGroupByID = `select ` + sessionGroupColumns + ` ` + sessionGroupFrom + ` where g.id = $1::uuid group by g.id`

func getSessionGroup(ctx context.Context, q store.Queryer, id string) (SessionGroup, error) {
	group, err := scanSessionGroup(q.QueryRow(ctx, sessionGroupByID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionGroup{}, ErrSessionGroupNotFound
	}
	return group, err
}

// sessionGroupsKey is the lock that serialises every group write. The members' primary key and
// the name index already refuse membership and name races; the lock is for the title rule, which
// reads other groups' rows, so a rename and a removal checked at once cannot together strand a
// titled session. It also puts a group's updated_at in commit order, since UpdateSessionGroup
// stamps it under the lock.
//
// It is the first lock of each group write, and the reads that decide the write run under it;
// the change log's lock comes after every read, with the writes. Both are waited for before the
// write's transaction begins (beginSessionGroupWrite), and the transaction takes both again at its
// start, ahead of its writes (queueSessionGroupLocks). A group write of the build before this one
// takes the two inside its transaction, in the same order with its reads between them, so the
// writes of the two builds wait for each other on this lock. No other transaction takes this
// lock, so none can hold the change log's lock and wait for it.
func sessionGroupsKey() store.AdvisoryKey {
	const lock = `hashtext('delivery-session-groups')`
	return store.AdvisoryKey{
		What:    "the delivery session groups",
		Session: `select pg_advisory_lock(` + lock + `)`,
		Xact:    `select pg_advisory_xact_lock(` + lock + `)`,
		Unlock:  `select pg_advisory_unlock(` + lock + `)`,
	}
}

// errSessionGroupUnchanged is an edit whose reads found it changes nothing (UpdateSessionGroup):
// its hold ends before the change log's lock, and no transaction begins.
var errSessionGroupUnchanged = errors.New("the session group edit changes nothing")

// beginSessionGroupWrite begins a group write's transaction (store.Pool.BeginHolding) once it
// holds the session groups' lock, has run decide under it on the held connection - the reads that
// decide the write, nil for a write that reads nothing - and holds the change log's lock, each
// lock waited for in session-level tries before the transaction begins, so the transaction waits
// for neither. The reads thus come before the change log's lock, as they come before it in the
// transaction of the build before this one, and the write holds that lock for its transaction
// alone. An error of decide comes back as it is, with both locks given back and no transaction.
func beginSessionGroupWrite(ctx context.Context, pool *store.Pool, decide func(context.Context, store.Queryer) error) (pgx.Tx, error) {
	return pool.BeginHolding(ctx, pgx.TxOptions{},
		store.HoldKeys(sessionGroupsKey()).Then(decide),
		store.HoldKeys(ChangeLogKey()))
}

// queueSessionGroupLocks queues a group write's own takes of its two locks into batch, the session
// groups' and then the change log's (queueLockChanges), so the statements queued after them run
// under them in the batch's one round trip. The write's group and member statements each log a
// change, so the first of them would take the change log's lock after its row, in the middle of
// the transaction: the lock is taken first, before any row of the group tables, their one
// position for it. Under beginSessionGroupWrite's hold each is granted at once.
func queueSessionGroupLocks(batch *pgx.Batch) {
	key := sessionGroupsKey()
	store.QueueExec(batch, "take the delivery session groups' lock", key.Xact, key.Args...)
	queueLockChanges(batch)
}

// writeSessionGroup writes group id as decide decides, and answers that group: decide runs the
// reads that decide the write (the title rule's read of every pull request's sessions, the members
// it checks) under the session groups' lock and before the change log's (beginSessionGroupWrite),
// and answers the statements the write adds, or nil for a write that changes nothing, which ends
// with errSessionGroupUnchanged before the change log's lock. The transaction then sends those
// statements (sendSessionGroupWrite) and commits, so the write holds the change log's lock for its
// transaction's begin, one round trip and its commit alone.
func writeSessionGroup(ctx context.Context, pool *store.Pool, id string, decide func(context.Context, store.Queryer) (func(*pgx.Batch), error)) (SessionGroup, error) {
	var queue func(*pgx.Batch)
	tx, err := beginSessionGroupWrite(ctx, pool, func(ctx context.Context, q store.Queryer) error {
		var err error
		if queue, err = decide(ctx, q); err == nil && queue == nil {
			return errSessionGroupUnchanged
		}
		return err
	})
	if err != nil {
		return SessionGroup{}, err
	}
	defer tx.Rollback(ctx)
	group, err := sendSessionGroupWrite(ctx, tx, id, queue)
	if err != nil {
		return SessionGroup{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return SessionGroup{}, err
	}
	return group, nil
}

// sendSessionGroupWrite sends in tx, in one round trip, the write's two locks
// (queueSessionGroupLocks), the statements queue adds and the read of group id as they leave it,
// and answers that group.
func sendSessionGroupWrite(ctx context.Context, tx pgx.Tx, id string, queue func(*pgx.Batch)) (SessionGroup, error) {
	batch := &pgx.Batch{}
	queueSessionGroupLocks(batch)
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

// refuseTitleClash holds a group's name to the title rule: a name may be a session's title only
// while the group holds every session the population names under that title, so a Parent agent
// label means one thing. A write that sets the name (a create or a rename) is refused for any
// session outside the group with that title. A write that keeps the name is refused only for a
// session it removes: a session that took the group's name as its title after the group was
// named is already outside it, and the timeline tells the two apart by showing that session's id
// beside its title (api/delivery.go), so it does not block edits that change nothing about it.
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
// session groups' lock, a session another group holds, a name another group has, and a name that
// is the title of a session outside the group (writeSessionGroup). name is already trimmed and
// sessions de-duplicated and non-empty. The group's id is drawn here, a random UUID as the
// column's default draws one, so its writes and the read of it go in one round trip.
func CreateSessionGroup(ctx context.Context, pool *store.Pool, name string, sessions []string, actor model.Actor) (SessionGroup, error) {
	if len(sessions) == 0 {
		return SessionGroup{}, ErrSessionGroupEmpty
	}
	id := uuid.NewString()
	return writeSessionGroup(ctx, pool, id, func(ctx context.Context, q store.Queryer) (func(*pgx.Batch), error) {
		if err := refuseHeldSessions(ctx, q, nil, sessions); err != nil {
			return nil, err
		}
		if err := refuseTakenName(ctx, q, nil, name); err != nil {
			return nil, err
		}
		if err := refuseTitleClash(ctx, q, name, sessions, nil, true); err != nil {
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
		return func(batch *pgx.Batch) {
			batch.Queue(`
				insert into delivery_session_groups (id, name, created_by, updated_by) values ($1::uuid, $2, $3, $3)
			`, id, name, actorJSON)
			batch.Queue(`
				insert into delivery_session_group_members (session_id, group_id)
				select unnest($1::text[]), $2::uuid
			`, sessions, id)
		}, nil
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
// new. That decision is a read under the session groups' lock, so such an edit never waits for or
// takes the change log's lock, and begins no transaction.
func UpdateSessionGroup(ctx context.Context, pool *store.Pool, id string, update SessionGroupUpdate, actor model.Actor) (SessionGroup, error) {
	var current SessionGroup
	group, err := writeSessionGroup(ctx, pool, id, func(ctx context.Context, q store.Queryer) (func(*pgx.Batch), error) {
		var queue func(*pgx.Batch)
		var err error
		current, queue, err = planSessionGroupUpdate(ctx, q, id, update, actor)
		return queue, err
	})
	if errors.Is(err, errSessionGroupUnchanged) {
		return current, nil
	}
	return group, err
}

// planSessionGroupUpdate reads, through q and under the session groups' lock, the group id as it
// stands and what update changes of it, and answers that group and the statements that write the
// change, nil where update changes nothing.
func planSessionGroupUpdate(ctx context.Context, q store.Queryer, id string, update SessionGroupUpdate, actor model.Actor) (SessionGroup, func(*pgx.Batch), error) {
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
	if err := refuseTitleClash(ctx, q, name, members, removed, setsName); err != nil {
		return SessionGroup{}, nil, err
	}
	actorJSON, err := json.Marshal(actor)
	if err != nil {
		return SessionGroup{}, nil, fmt.Errorf("encode session group editor: %w", err)
	}
	// updated_at is the statement's own moment, clock_timestamp(), read under the lock, and always
	// later than what the row holds, by at least a microsecond (the column's resolution). A write
	// of the build before this one begins its transaction before it takes the lock, and now() is
	// that beginning, so of two writes of one group the one that began first and committed last
	// would stamp the earlier time, and a reader that keeps whichever version has the later
	// updated_at would keep the version it overwrote. The floor, the stored value, keeps a clock
	// that stepped back from moving the column backwards, as issueUpdatedNow does for an issue
	// (api/issue_patch.go); the step past it keeps two versions of a group from tying, which a
	// reader comparing them could not order.
	return current, func(batch *pgx.Batch) {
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
	}, nil
}

// DeleteSessionGroup deletes the group id and its memberships, so its sessions show as themselves
// again; ErrSessionGroupNotFound when no group has that id. It reads nothing before its write, so
// it holds the session groups' lock and then the change log's before its transaction begins
// (beginSessionGroupWrite), and sends its delete with the two locks before it in one round trip
// (queueSessionGroupLocks), as writeSessionGroup sends a write's statements.
func DeleteSessionGroup(ctx context.Context, pool *store.Pool, id string) error {
	tx, err := beginSessionGroupWrite(ctx, pool, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	batch := &pgx.Batch{}
	queueSessionGroupLocks(batch)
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
