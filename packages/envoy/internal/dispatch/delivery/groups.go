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

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

func groupFromRecord(row deliverystore.SessionGroupRecord) (SessionGroup, error) {
	group := SessionGroup{ID: row.ID, Name: row.Name, Sessions: row.Sessions, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	if err := json.Unmarshal(row.CreatedBy, &group.CreatedBy); err != nil {
		return SessionGroup{}, fmt.Errorf("decode session group creator: %w", err)
	}
	if err := json.Unmarshal(row.UpdatedBy, &group.UpdatedBy); err != nil {
		return SessionGroup{}, fmt.Errorf("decode session group editor: %w", err)
	}
	return group, nil
}

func ListSessionGroups(ctx context.Context, q store.Queryer) ([]SessionGroup, error) {
	rows, err := deliverystore.ListSessionGroups(ctx, q)
	if err != nil {
		return nil, err
	}
	groups := make([]SessionGroup, 0, len(rows))
	for _, row := range rows {
		group, err := groupFromRecord(row)
		if err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}
	return groups, nil
}

func getSessionGroup(ctx context.Context, q store.Queryer, id string) (SessionGroup, error) {
	row, err := deliverystore.SessionGroup(ctx, q, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return SessionGroup{}, ErrSessionGroupNotFound
	}
	if err != nil {
		return SessionGroup{}, err
	}
	return groupFromRecord(row)
}

func lockSessionGroups(ctx context.Context, tx pgx.Tx) error {
	return deliverystore.LockSessionGroups(ctx, tx)
}

func refuseHeldSessions(ctx context.Context, tx pgx.Tx, groupID *string, sessions []string) error {
	held, found, err := deliverystore.HeldGroupSession(ctx, tx, groupID, sessions)
	if err != nil {
		return err
	}
	if found {
		return &SessionInGroupError{Session: held.Session, GroupID: held.GroupID, GroupName: held.GroupName}
	}
	return nil
}

func refuseTakenName(ctx context.Context, tx pgx.Tx, groupID *string, name string) error {
	taken, found, err := deliverystore.TakenGroupName(ctx, tx, groupID, name)
	if err != nil {
		return err
	}
	if found {
		return &SessionGroupNameTakenError{Name: taken}
	}
	return nil
}

func sessionsTitled(ctx context.Context, tx pgx.Tx, name string, members []string) ([]string, error) {
	sessionIDs, err := deliverystore.ListPopulationSessionIDs(ctx, tx)
	if err != nil {
		return nil, err
	}
	titles, err := deliverystore.ResolveSessionTitles(ctx, tx, sessionIDs)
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
	row, err := deliverystore.WriteSessionGroup(ctx, tx, id, name, actorJSON, true, sessions, nil)
	if err != nil {
		return SessionGroup{}, err
	}
	return groupFromRecord(row)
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
	row, err := deliverystore.WriteSessionGroup(ctx, tx, id, name, actorJSON, false, added, removed)
	if err != nil {
		return SessionGroup{}, err
	}
	return groupFromRecord(row)
}

func DeleteSessionGroup(ctx context.Context, tx pgx.Tx, id string) error {
	if err := lockSessionGroups(ctx, tx); err != nil {
		return err
	}
	err := deliverystore.DeleteSessionGroup(ctx, tx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSessionGroupNotFound
	}
	return err
}
