package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// OwnerManagesSessionGroups reads complete shared membership before applying the caller's
// canonical session visibility.
const OwnerManagesSessionGroups store.OwnerRule = "read complete session groups and answer only admitted groups"

func sessionGroupContext(ctx context.Context) context.Context {
	if reader, socket := model.SocketReader(ctx); socket {
		viewer := store.Viewer{}
		if reader.Viewer != nil {
			viewer = store.Viewer{
				Person: reader.Viewer.Person, Session: reader.Viewer.Session, Sees: reader.Viewer.Sees,
				SessionProven: reader.Viewer.SessionProven,
				HeldTo:        reader.Viewer.HeldTo, Open: reader.Viewer.Open, EveryProject: reader.Viewer.EveryProject,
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
	return `coalesce((
		select ` + sessionGroupSessionPolicy + ` from public.agent_sessions group_session
		where group_session.id = ` + session + `), (select public.dispatch_viewer_open()))`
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
