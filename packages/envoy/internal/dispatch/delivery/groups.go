package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
