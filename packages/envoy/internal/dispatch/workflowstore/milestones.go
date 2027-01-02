package workflowstore

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Milestone holds the plan work grouped under a single outcome of an issue.
type Milestone struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	Order           int            `json:"order"`
	Tasks           []string       `json:"tasks" nullable:"false"`
	DoneAt          *time.Time     `json:"done_at"`
	DueDate         *string        `json:"due_date"`
	DueDateBy       *model.Actor   `json:"due_date_by"`
	DueDateSetAt    *time.Time     `json:"due_date_set_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	UpdatedBy       model.Actor    `json:"updated_by"`
	Issues          []string       `json:"issues" nullable:"false"`
	WaitsFor        MilestoneWaits `json:"-"`
	ExpectedAt      *time.Time     `json:"expected_at" required:"true"`
	ExpectedFirstAt *time.Time     `json:"expected_first_at" required:"true"`
	ExpectedSetAt   *time.Time     `json:"expected_set_at" required:"true"`
	ExpectedSetBy   *model.Actor   `json:"expected_set_by" required:"true"`
	Status          *string        `json:"status" required:"true" enum:"not_started,under_way,blocked"`
	StatusNote      *string        `json:"status_note" required:"true" maxLength:"200"`
	StatusSetAt     *time.Time     `json:"status_set_at" required:"true"`
	StatusSetBy     *model.Actor   `json:"status_set_by" required:"true"`
}

// MilestoneWaits holds the milestones, issues and asks that one milestone waits for.
type MilestoneWaits struct {
	Milestones []string `json:"milestones" nullable:"false"`
	Issues     []string `json:"issues" nullable:"false"`
	Asks       []string `json:"asks" nullable:"false"`
}

// IssueMilestones reads the issue's milestones now or at the given time.
// Each read takes the newest value of each field since the milestone was made.
func IssueMilestones(ctx context.Context, q store.Queryer, issue string, at *time.Time) ([]Milestone, error) {
	rows, err := q.Query(ctx, `
		select facts.attributes || jsonb_build_object(
		         'id', substr(member.from_id, char_length($1) + 2),
		         'status', facts.attributes->'status'->'status', 'status_note', facts.attributes->'status'->'note'
		       ),
		       facts.updated_at, facts.updated_by, facts.due_date_set_at, facts.due_date_by,
		       coalesce(facts.attributes->'waits_for', '{}'::jsonb), facts.expected_set_at, facts.expected_set_by,
		       facts.status_set_at, facts.status_set_by
		from graph_tuples member
		join lateral (
			select seq, to_id from graph_tuples
			where from_kind = $2 and from_id = member.from_id and kind = 'removed' and to_kind = 'value' and asserted
			  and ($3::timestamptz is null or at <= $3)
			order by seq desc limit 1
		) born on born.to_id = 'false'
		cross join lateral (
			select jsonb_object_agg(kind, case when kind = 'name' then to_jsonb(to_id) else to_id::jsonb end) as attributes,
			       (array_agg(at order by seq desc))[1] as updated_at,
			       (array_agg(who order by seq desc))[1] as updated_by,
			       max(at) filter (where kind = 'due_date') as due_date_set_at,
			       (array_agg(who) filter (where kind = 'due_date'))[1] as due_date_by,
			       max(at) filter (where kind = 'expected_at') as expected_set_at,
			       (array_agg(who) filter (where kind = 'expected_at'))[1] as expected_set_by,
			       max(at) filter (where kind = 'status' and to_id <> 'null') as status_set_at,
			       (array_agg(who) filter (where kind = 'status' and to_id <> 'null'))[1] as status_set_by
			from (
				select distinct on (kind) kind, to_id, at, who, seq from graph_tuples
				where from_kind = $2 and from_id = member.from_id and to_kind = 'value' and asserted
				  and kind in ('name', 'order', 'tasks', 'done_at', 'due_date', 'issues', 'waits_for', 'expected_at', 'expected_first_at', 'status')
				  and seq > born.seq and ($3::timestamptz is null or at <= $3)
				order by kind, seq desc
			) newest
		) facts
		where member.from_kind = $2 and member.kind = 'part_of' and member.to_kind = 'issue'
		  and member.to_id = $1 and member.asserted
		order by (facts.attributes ->> 'order')::bigint, member.from_id collate "C"
	`, issue, KindMilestone, at)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Milestone, error) {
		var record Milestone
		if err := row.Scan(&record, &record.UpdatedAt, &record.UpdatedBy, &record.DueDateSetAt, &record.DueDateBy,
			&record.WaitsFor, &record.ExpectedSetAt, &record.ExpectedSetBy, &record.StatusSetAt, &record.StatusSetBy); err != nil {
			return Milestone{}, err
		}
		record.UpdatedAt = record.UpdatedAt.UTC()
		if record.DueDateSetAt != nil {
			record.DueDateSetAt = new(record.DueDateSetAt.UTC())
		}
		if record.ExpectedAt == nil {
			record.ExpectedFirstAt, record.ExpectedSetAt, record.ExpectedSetBy = nil, nil, nil
		} else if record.ExpectedSetAt != nil {
			record.ExpectedSetAt = new(record.ExpectedSetAt.UTC())
		}
		if record.StatusSetAt != nil {
			record.StatusSetAt = new(record.StatusSetAt.UTC())
		}
		return record, nil
	})
}

// PutMilestone appends the fields that changed, or a removal, and reports whether it wrote anything.
// The caller holds the issue lock across validation, reading before and writing milestone.
// A creation without a due date clears the cached date before starting the new lifetime.
func PutMilestone(ctx context.Context, tx pgx.Tx, issue string, before *Milestone, milestone Milestone, remove bool) (bool, error) {
	stated := []attribute{textAttribute(AttributeIssue, issue)}
	creates := before == nil && !remove
	switch {
	case remove:
		stated = append(stated, encodedAttribute("removed", []byte("true")))
	case creates:
		if milestone.DueDate == nil {
			stated = append(stated, encodedAttribute("due_date", []byte("null")))
		}
		stated = append(stated, encodedAttribute("removed", []byte("false")))
		before = &Milestone{}
	}
	if !remove {
		if creates || before.Name != milestone.Name {
			stated = append(stated, textAttribute("name", milestone.Name))
		}
		if creates || before.Order != milestone.Order {
			stated = append(stated, numberAttribute("order", int64(milestone.Order)))
		}
		if milestone.Tasks == nil {
			milestone.Tasks = []string{}
		}
		if milestone.WaitsFor.Asks == nil {
			milestone.WaitsFor.Asks = []string{}
		}
		wasDone, done := before.DoneAt, milestone.DoneAt
		doneChanged := wasDone != done && (wasDone == nil || done == nil || !wasDone.Equal(*done))
		wasDue, due := before.DueDate, milestone.DueDate
		dueChanged := wasDue != due && (wasDue == nil || due == nil || *wasDue != *due)
		waitsChanged := !slices.Equal(before.WaitsFor.Milestones, milestone.WaitsFor.Milestones) ||
			!slices.Equal(before.WaitsFor.Issues, milestone.WaitsFor.Issues) ||
			!slices.Equal(before.WaitsFor.Asks, milestone.WaitsFor.Asks)
		type statusValue struct {
			Status string  `json:"status"`
			Note   *string `json:"note"`
		}
		var status *statusValue
		if milestone.Status != nil {
			status = &statusValue{Status: *milestone.Status, Note: milestone.StatusNote}
		}
		for _, field := range []struct {
			name    string
			value   any
			changed bool
		}{
			{AttributeTasks, milestone.Tasks, creates || !slices.Equal(before.Tasks, milestone.Tasks)},
			{"done_at", done, creates || doneChanged},
			{"due_date", due, dueChanged},
			{"issues", milestone.Issues, !slices.Equal(before.Issues, milestone.Issues)},
			{"waits_for", milestone.WaitsFor, waitsChanged},
			{"expected_at", milestone.ExpectedAt, milestoneTimeChanged(before.ExpectedAt, milestone.ExpectedAt)},
			{"expected_first_at", milestone.ExpectedFirstAt, milestoneTimeChanged(before.ExpectedFirstAt, milestone.ExpectedFirstAt)},
			{"status", status, milestone.StatusChangeFrom(before) != nil},
		} {
			if !field.changed {
				continue
			}
			value, err := json.Marshal(field.value)
			if err != nil {
				return false, err
			}
			stated = append(stated, encodedAttribute(field.name, value))
		}
	}
	replaced := make([]string, 0, len(stated)-1)
	for _, field := range stated[1:] {
		replaced = append(replaced, field.name)
	}
	_, _, set, err := putNode(ctx, tx, nodeWrite{
		node: graphstore.TypeMilestone, id: issue + "/" + milestone.ID, issue: issue, makes: creates,
		actor: milestone.UpdatedBy, at: milestone.UpdatedAt, stated: stated,
		replaces: func(map[string]json.RawMessage) ([]string, error) { return replaced, nil },
	})
	return len(set) != 0, err
}

func milestoneTimeChanged(before, after *time.Time) bool {
	return before != after && (before == nil || after == nil || !before.Equal(*after))
}

// StatusChangeFrom compares the explicit status and its reason.
func (milestone Milestone) StatusChangeFrom(before *Milestone) *model.MilestoneStatusChange {
	var previousStatus, previousNote *string
	if before != nil {
		previousStatus, previousNote = before.Status, before.StatusNote
	}
	noteChanged := milestoneTextChanged(previousNote, milestone.StatusNote)
	if !noteChanged && !milestoneTextChanged(previousStatus, milestone.Status) {
		return nil
	}
	return &model.MilestoneStatusChange{Before: previousStatus, After: milestone.Status, NoteChanged: noteChanged}
}

func milestoneTextChanged(before, after *string) bool {
	return before != after && (before == nil || after == nil || *before != *after)
}
