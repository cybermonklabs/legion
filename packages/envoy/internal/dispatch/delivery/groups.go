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

// OwnerManagesSessionGroups reads complete shared membership before applying the caller's
// canonical session visibility, and changes only groups whose complete membership it admits.
const OwnerManagesSessionGroups store.OwnerRule = "read complete session groups and change only admitted groups"

func sessionGroupContext(ctx context.Context) context.Context {
	if reader, socket := model.SocketReader(ctx); socket {
		viewer := store.Viewer{}
		if reader.Viewer != nil {
			viewer = store.Viewer{
				Person: reader.Viewer.Person, Session: reader.Viewer.Session, Sees: reader.Viewer.Sees,
				HeldTo: reader.Viewer.HeldTo, Open: reader.Viewer.Open,
			}
		}
		return store.WithViewer(ctx, viewer)
	}
	return ctx
}

var sessionGroupSessionPolicy = func() string {
	predicate, err := store.RowSecurityPredicate(store.RowSecurityClasses, "agent_sessions", "group_session", store.RowSecurityViewer{
		Projects: `(select public.dispatch_viewer_projects())`,
		Open:     `(select public.dispatch_viewer_open())`,
		Parties:  `(select public.dispatch_viewer_parties())`,
	})
	if err != nil {
		panic(err)
	}
	return predicate
}()

func sessionGroupSessionVisible(session string) string {
	return `(nullif(current_setting('dispatch.viewer_open', true), '') is null or coalesce((
		select ` + sessionGroupSessionPolicy + ` from public.agent_sessions group_session
		where group_session.id = ` + session + `), (select public.dispatch_viewer_open())))`
}

func sessionGroupVisible(group string) string {
	return `not exists (select from public.delivery_session_group_members group_member
		where group_member.group_id = ` + group + ` and not ` + sessionGroupSessionVisible("group_member.session_id") + `)`
}

type SessionGroup struct {
	ID        string      `json:"id"`
	Name      string      `json:"name"`
	Sessions  []string    `json:"sessions"`
	CreatedBy model.Actor `json:"created_by"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedBy model.Actor `json:"updated_by"`
	UpdatedAt time.Time   `json:"updated_at"`
}

const SessionGroupValuePrefix = "group:"

func (g SessionGroup) ParentAgentValue() string {
	return SessionGroupValuePrefix + g.ID
}

var ErrSessionGroupNotFound = errors.New("no such session group")

var ErrSessionGroupEmpty = errors.New("a session group holds at least one session; delete the group instead")

type SessionInGroupError struct {
	Session   string
	GroupID   string
	GroupName string
}

func (e *SessionInGroupError) Error() string {
	return fmt.Sprintf("session %s is already in the group %q; remove it there first", e.Session, e.GroupName)
}

type SessionGroupNameTakenError struct {
	Name string
}

func (e *SessionGroupNameTakenError) Error() string {
	return fmt.Sprintf("a session group named %q already exists", e.Name)
}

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
	join delivery_session_group_members m on m.group_id = g.id`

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
	ctx = sessionGroupContext(ctx)
	groups := []SessionGroup{}
	err := store.AsOwnerIn(ctx, q, OwnerManagesSessionGroups, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `select `+sessionGroupColumns+` `+sessionGroupFrom+`
			where `+sessionGroupVisible("g.id")+`
			group by g.id order by lower(g.name), g.id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			group, err := scanSessionGroup(rows)
			if err != nil {
				return err
			}
			groups = append(groups, group)
		}
		return rows.Err()
	})
	return groups, err
}

var sessionGroupByID = `select ` + sessionGroupColumns + ` ` + sessionGroupFrom +
	` where g.id = $1::uuid and ` + sessionGroupVisible("g.id") + ` group by g.id`

func getSessionGroup(ctx context.Context, q store.Queryer, id string) (SessionGroup, error) {
	var group SessionGroup
	err := store.AsOwnerIn(ctx, q, OwnerManagesSessionGroups, func(q store.Queryer) error {
		var err error
		group, err = scanSessionGroup(q.QueryRow(ctx, sessionGroupByID, id))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionGroup{}, ErrSessionGroupNotFound
	}
	return group, err
}

// SessionGroupExists reports only a group whose complete membership the caller can read.
func SessionGroupExists(ctx context.Context, q store.Queryer, id string) (bool, error) {
	_, err := getSessionGroup(sessionGroupContext(ctx), q, id)
	if errors.Is(err, ErrSessionGroupNotFound) {
		return false, nil
	}
	return err == nil, err
}

func refuseUnseenGroupSessions(ctx context.Context, tx pgx.Tx, sessions []string) error {
	var hidden bool
	err := store.AsOwnerIn(ctx, tx, OwnerManagesSessionGroups, func(q store.Queryer) error {
		return q.QueryRow(ctx, `select exists (select from unnest($1::text[]) named(id)
			where not `+sessionGroupSessionVisible("named.id")+`)`, sessions).Scan(&hidden)
	})
	if err != nil {
		return err
	}
	if hidden {
		return ErrSessionGroupNotFound
	}
	return nil
}

func lockSessionGroups(ctx context.Context, tx pgx.Tx) error {
	if err := store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtext('delivery-session-groups'))`); err != nil {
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
	if err := store.AsOwner(ctx, tx, OwnerManagesSessionGroups, func(tx pgx.Tx) error {
		return tx.SendBatch(ctx, batch).Close()
	}); err != nil {
		return SessionGroup{}, err
	}
	return group, nil
}

func refuseHeldSessions(ctx context.Context, tx pgx.Tx, groupID *string, sessions []string) error {
	if len(sessions) == 0 {
		return nil
	}
	var held SessionInGroupError
	var visible bool
	err := store.AsOwnerIn(ctx, tx, OwnerManagesSessionGroups, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select m.session_id, g.id::text, g.name, `+sessionGroupVisible("g.id")+`
			from delivery_session_group_members m
			join delivery_session_groups g on g.id = m.group_id
			where m.session_id = any($1) and g.id is distinct from $2::uuid
			order by m.session_id
			limit 1
		`, sessions, groupID).Scan(&held.Session, &held.GroupID, &held.GroupName, &visible)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !visible {
		return ErrSessionGroupNotFound
	}
	return &held
}

func refuseTakenName(ctx context.Context, tx pgx.Tx, groupID *string, name string) error {
	var taken string
	var visible bool
	err := store.AsOwnerIn(ctx, tx, OwnerManagesSessionGroups, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select g.name, `+sessionGroupVisible("g.id")+` from delivery_session_groups g
			where lower(g.name) = lower($1) and g.id is distinct from $2::uuid
		`, name, groupID).Scan(&taken, &visible)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !visible {
		return ErrSessionGroupNotFound
	}
	return &SessionGroupNameTakenError{Name: taken}
}

func sessionsTitled(ctx context.Context, tx pgx.Tx, name string, members []string) ([]string, error) {
	var sessionIDs []string
	err := store.AsOwnerIn(ctx, tx, OwnerManagesSessionGroups, func(q store.Queryer) error {
		rows, err := q.Query(ctx, `select distinct named.id
			from delivery_pull_requests pr cross join lateral unnest(pr.sessions) named(id)
			where `+sessionGroupSessionVisible("named.id")+` order by named.id`)
		if err != nil {
			return err
		}
		sessionIDs, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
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

func CreateSessionGroup(ctx context.Context, tx pgx.Tx, name string, sessions []string, actor model.Actor) (SessionGroup, error) {
	if len(sessions) == 0 {
		return SessionGroup{}, ErrSessionGroupEmpty
	}
	if err := lockSessionGroups(ctx, tx); err != nil {
		return SessionGroup{}, err
	}
	if err := refuseUnseenGroupSessions(ctx, tx, sessions); err != nil {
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

type SessionGroupUpdate struct {
	Name   *string
	Add    []string
	Remove []string
}

func UpdateSessionGroup(ctx context.Context, tx pgx.Tx, id string, update SessionGroupUpdate, actor model.Actor) (SessionGroup, error) {
	if err := lockSessionGroups(ctx, tx); err != nil {
		return SessionGroup{}, err
	}
	current, err := getSessionGroup(ctx, tx, id)
	if err != nil {
		return SessionGroup{}, err
	}
	if err := refuseUnseenGroupSessions(ctx, tx, slices.Concat(update.Add, update.Remove)); err != nil {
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

func DeleteSessionGroup(ctx context.Context, tx pgx.Tx, id string) error {
	if err := lockSessionGroups(ctx, tx); err != nil {
		return err
	}
	if _, err := getSessionGroup(ctx, tx, id); err != nil {
		return err
	}
	batch := &pgx.Batch{}
	queueLockChanges(batch)
	batch.Queue(`delete from delivery_session_groups g where id = $1::uuid
		and exists (select from delivery_session_group_members m where m.group_id = g.id)
		returning id::text`, id).QueryRow(func(row pgx.Row) error {
		err := row.Scan(new(string))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSessionGroupNotFound
		}
		return err
	})
	return store.AsOwner(ctx, tx, OwnerManagesSessionGroups, func(tx pgx.Tx) error {
		return tx.SendBatch(ctx, batch).Close()
	})
}
