package workflowstore

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Milestone holds the plan work grouped under a single outcome of an issue.
type Milestone struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Order        int          `json:"order"`
	Tasks        []string     `json:"tasks" nullable:"false"`
	DoneAt       *time.Time   `json:"done_at"`
	DueDate      *string      `json:"due_date"`
	DueDateBy    *model.Actor `json:"due_date_by"`
	DueDateSetAt *time.Time   `json:"due_date_set_at"`
	UpdatedAt    time.Time    `json:"updated_at"`
	UpdatedBy    model.Actor  `json:"updated_by"`
}

const milestoneStateAttribute = "milestone_state"

type milestoneState struct {
	Milestone
	Removed bool `json:"removed"`
}

// IssueMilestones reads the live milestones of issue, or those that stood at at.
func IssueMilestones(ctx context.Context, q store.Queryer, issue string, at *time.Time) ([]Milestone, error) {
	rows, err := q.Query(ctx, `
		select value.to_id, value.at, value.who
		from workflow_tuples member
		cross join lateral (
			select to_id, at, who from workflow_tuples
			where from_kind = $2 and from_id = member.from_id and kind = $3 and to_kind = 'value'
			  and ($4::timestamptz is null or at <= $4)
			order by seq desc limit 1
		) value
		where member.from_kind = $2 and member.kind = 'part_of' and member.to_kind = 'issue' and member.to_id = $1
	`, issue, KindMilestone, milestoneStateAttribute, at)
	if err != nil {
		return nil, err
	}
	states, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (milestoneState, error) {
		var encoded string
		var changedAt time.Time
		var changedBy model.Actor
		if err := row.Scan(&encoded, &changedAt, &changedBy); err != nil {
			return milestoneState{}, err
		}
		var state milestoneState
		if err := json.Unmarshal([]byte(encoded), &state); err != nil {
			return milestoneState{}, err
		}
		state.UpdatedAt, state.UpdatedBy = changedAt.UTC(), changedBy
		return state, nil
	})
	if err != nil {
		return nil, err
	}
	records := make([]Milestone, 0, len(states))
	for _, state := range states {
		if !state.Removed {
			records = append(records, state.Milestone)
		}
	}
	slices.SortFunc(records, func(a, b Milestone) int {
		return cmp.Or(cmp.Compare(a.Order, b.Order), cmp.Compare(a.ID, b.ID))
	})
	return records, nil
}

// PutMilestone appends the new state, or a tombstone. The caller holds the issue
// lock across validation, reading the old state and writing the new one.
func PutMilestone(ctx context.Context, tx pgx.Tx, issue string, milestone Milestone, remove bool) error {
	encoded, err := json.Marshal(milestoneState{Milestone: milestone, Removed: remove})
	if err != nil {
		return err
	}
	_, _, err = putNode(ctx, tx, nodeWrite{
		kind: KindMilestone, id: issue + "/" + milestone.ID, issue: issue, makes: !remove,
		actor: milestone.UpdatedBy, at: milestone.UpdatedAt,
		stated: []attribute{textAttribute(AttributeIssue, issue), encodedAttribute(milestoneStateAttribute, encoded)},
		replaces: func(map[string]json.RawMessage) ([]string, error) {
			return []string{milestoneStateAttribute}, nil
		},
	})
	return err
}
