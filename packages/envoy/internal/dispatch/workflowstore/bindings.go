package workflowstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	kindBinding   = "sub_workflow"
	relationBinds = "binds"
)

// InlineViewExists reads the immutable origin of an issue even after its plan no
// longer holds the declaring task.
func InlineViewExists(issue string) string {
	return `exists (select from workflow_tuples b where b.to_kind = '` + KindIssue + `' and b.to_id = ` + issue +
		` and b.kind = '` + relationBinds + `' and b.from_kind = '` + kindBinding + `' and b.asserted)`
}

// Binding is a reservation under the declaring plan block, independent of the order
// in which the daemon delivers the reservation and publishes that plan.
type Binding struct {
	Parent     string `json:"issue"`
	Task       string `json:"task"`
	BlockID    string `json:"block_id"`
	Generation int64  `json:"generation"`
	Version    int    `json:"version"`
	Child      string `json:"child"`
	View       bool   `json:"view"`
	Revision   int64  `json:"revision"`
}

func (b Binding) id() string { return b.Parent + "/" + b.BlockID }

// ReadBinding reads the latest reservation regardless of whether the newest plan still uses it.
func ReadBinding(ctx context.Context, q store.Queryer, parent, blockID string) (Binding, error) {
	var raw []byte
	err := q.QueryRow(ctx, `select attributes from workflow_nodes where kind = '`+kindBinding+`' and id = $1`, (Binding{Parent: parent, BlockID: blockID}).id()).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return Binding{}, nil
	}
	if err != nil {
		return Binding{}, err
	}
	var binding Binding
	err = json.Unmarshal(raw, &binding)
	return binding, err
}

// PutBinding runs under the project's owner lock so two declarations cannot reserve
// the same child before either can see the other's relation.
func PutBinding(ctx context.Context, tx pgx.Tx, b Binding, actor model.Actor, at time.Time) (Binding, error) {
	id := b.id()
	if err := tx.QueryRow(ctx, `select nextval(pg_get_serial_sequence('workflow_tuples', 'seq'))`).Scan(&b.Revision); err != nil {
		return Binding{}, err
	}
	stated := []attribute{
		{AttributeIssue, b.Parent, b.Parent}, {"task", b.Task, b.Task}, {"block_id", b.BlockID, b.BlockID},
		{AttributeGeneration, b.Generation, strconv.FormatInt(b.Generation, 10)}, {AttributeVersion, b.Version, strconv.Itoa(b.Version)},
		{"child", b.Child, b.Child}, {"view", b.View, strconv.FormatBool(b.View)}, {"revision", b.Revision, strconv.FormatInt(b.Revision, 10)},
	}
	_, _, err := putNode(ctx, tx, nodeWrite{
		kind: kindBinding, id: id, issue: b.Parent, stated: stated, makes: true, actor: actor, at: at,
		replaces: func(map[string]json.RawMessage) ([]string, error) {
			return []string{"task", AttributeGeneration, AttributeVersion, "child", "view", "revision"}, nil
		},
		relations: func(map[string]string) []tuple {
			return []tuple{{kind: relationBinds, toKind: KindIssue, toID: b.Child}}
		},
	})
	if err == nil {
		_, err = tx.Exec(ctx, `select pg_notify($1, $2)`, PlansChannel, b.Parent)
	}
	return b, err
}

// BindingsOf finds the reservations and plans that name child through the inbound index.
// Candidates from older plans are not authoritative until matched against the newest plan.
func BindingsOf(ctx context.Context, q store.Queryer, child string) ([]Binding, error) {
	return readBindings(ctx, q, child, relationBinds)
}

func BindingsFrom(ctx context.Context, q store.Queryer, parent string) ([]Binding, error) {
	return readBindings(ctx, q, parent, RelationPartOf)
}

func readBindings(ctx context.Context, q store.Queryer, key, relation string) ([]Binding, error) {
	rows, err := q.Query(ctx, `
		select binding.attributes from (
			select distinct t.from_kind, t.from_id from workflow_tuples t
			where t.to_kind = '`+KindIssue+`' and t.to_id = $1 and t.kind = $2
			and t.from_kind in ('`+kindBinding+`', '`+KindPlan+`') and t.asserted
		) related join workflow_nodes n on n.kind = related.from_kind and n.id = related.from_id
		cross join lateral (
			select n.attributes where n.kind = '`+kindBinding+`'
			union all
			select jsonb_build_object('issue', n.attributes->'issue', 'task', task->'id', 'block_id', task->'block_id',
				'generation', n.attributes->'generation', 'version', n.attributes->'version', 'child', task->'issue', 'view', false)
			from jsonb_array_elements(n.attributes->'tasks') task
			where n.kind = '`+KindPlan+`' and task->>'issue' <> ''
		) binding
		join issues child on child.key = binding.attributes->>'child'
		left join issue_managers manager on manager.issue_key = child.key and n.kind = '`+KindPlan+`'
		join issues parent on parent.key = binding.attributes->>'issue' and parent.project_key = child.project_key
		where coalesce(manager.authority_parent, child.parent_key) = parent.key
		  and ($2 <> '`+relationBinds+`' or child.key = $1)
		order by n.kind <> '`+kindBinding+`', n.id
	`, key, relation)
	if err != nil {
		return nil, fmt.Errorf("read workflow bindings of %s: %w", key, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Binding, error) {
		var raw []byte
		if err := row.Scan(&raw); err != nil {
			return Binding{}, err
		}
		var binding Binding
		err := json.Unmarshal(raw, &binding)
		return binding, err
	})
}

// PublishedTask matches the declaration by block, not by a slug another plan can reuse.
func (b Binding) PublishedTask(plan *Plan) *PlanTask {
	if plan == nil || b.Generation > plan.Generation || !b.View && b.Generation != plan.Generation {
		return nil
	}
	if b.View && plan.Document != nil && plan.Document.Version < b.Version {
		return nil
	}
	index := slices.IndexFunc(plan.Tasks, func(task PlanTask) bool {
		if task.BlockID != b.BlockID || task.ID != b.Task {
			return false
		}
		if b.View {
			return task.Owner != "" && task.Issue == ""
		}
		return task.Issue == b.Child
	})
	if index < 0 {
		return nil
	}
	return &plan.Tasks[index]
}

// Follow the management parent for a bound workflow and the physical parent for
// an inline view. Old candidates can wake a page but cannot add records to it.
const relatedBindingIssues = `
	with recursive related(key) as (
		select $1::text
		union
		select neighbor.key from related r
		cross join lateral (
			select case when edge.kind = '` + relationBinds + `' then parent.key else child.key end as key
			from workflow_tuples edge
			join workflow_nodes n on n.kind = edge.from_kind and n.id = edge.from_id
			cross join lateral (
				select edge.to_id as child where edge.kind = '` + relationBinds + `'
				union all
				select b.to_id from workflow_tuples b
				where edge.kind = '` + RelationPartOf + `' and b.from_kind = n.kind and b.from_id = n.id
				and b.kind = '` + relationBinds + `' and b.to_kind = '` + KindIssue + `' and b.asserted
			) targets
			join issues child on child.key = targets.child
			left join issue_managers manager on manager.issue_key = child.key and n.kind = '` + KindPlan + `'
			join issues parent on parent.key = n.attributes->>'issue' and parent.project_key = child.project_key
			  and coalesce(manager.authority_parent, child.parent_key) = parent.key
			where edge.to_kind = '` + KindIssue + `' and edge.to_id = r.key
			and edge.from_kind in ('` + kindBinding + `', '` + KindPlan + `') and edge.asserted
		) neighbor
	)
`

// RelatedBindingIssues includes key itself, so an ordinary issue's run keeps
// waking exactly the view it woke before bindings existed.
func RelatedBindingIssues(ctx context.Context, q store.Queryer, key string) ([]string, error) {
	rows, err := q.Query(ctx, relatedBindingIssues+`select key from related`, key)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// BoundStepsRevision changes on plan publication, a run, a reservation, or a
// readiness observation. Ordinary steps pages keep their existing runs revision.
func BoundStepsRevision(ctx context.Context, q store.Queryer, key, stateField string) (string, error) {
	rows, err := q.Query(ctx, relatedBindingIssues+`
		select coalesce(string_agg(
			r.key || ':' || `+RunTuplesOf("r.key")+` || ':' || `+PlanTuplesOf("r.key")+` || ':' ||
			coalesce(c.observed_at::text, ''), ',' order by r.key), '')
		from related r left join legion_current c on c.issue_key = r.key and c.project = split_part(r.key, '-', 1) and c.field = $2
		where exists (select 1 from related where key <> $1)
	`, key, stateField)
	if err != nil {
		return "", err
	}
	return pgx.CollectExactlyOneRow(rows, pgx.RowTo[string])
}
