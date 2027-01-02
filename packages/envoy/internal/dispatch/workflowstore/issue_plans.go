package workflowstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// NewestPlan answers the plan of one issue's newest run, nil where the issue has none, as
// NewestPlans picks it.
func NewestPlan(ctx context.Context, q store.Queryer, issue string) (*Plan, error) {
	plans, err := NewestPlans(ctx, q, []string{issue})
	if err != nil {
		return nil, err
	}
	return plans[issue], nil
}

// NewestPlans answers, by issue, the plan of the newest run of each named issue that has one: the
// plan node of the issue of the highest generation, as ProjectPlans picks it (MadePlan.newerThan).
// It reads the `part_of` tuples into the issues as IssuesStepReads does, in one statement, so
// it costs those issues' own plans alone.
func NewestPlans(ctx context.Context, q store.Queryer, issues []string) (map[string]*Plan, error) {
	rows, err := q.Query(ctx, `
		select t.to_id, n.id, n.attributes, n.made_at
		from workflow_tuples t
		join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		where t.to_kind = '`+KindIssue+`' and t.to_id = any($1) and t.kind = '`+RelationPartOf+`'
			and t.from_kind = '`+KindPlan+`' and t.asserted
	`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the newest plans of %d issues: %w", len(issues), err)
	}
	defer rows.Close()
	newest := make(map[string]*MadePlan)
	for rows.Next() {
		var issue, id string
		var attributes []byte
		var made time.Time
		if err := rows.Scan(&issue, &id, &attributes, &made); err != nil {
			return nil, fmt.Errorf("read the newest plans of %d issues: %w", len(issues), err)
		}
		plan, err := planFrom(id, attributes)
		if err != nil {
			return nil, err
		}
		if candidate := (MadePlan{Plan: plan, Made: made}); candidate.newerThan(newest[issue]) {
			newest[issue] = &candidate
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the newest plans of %d issues: %w", len(issues), err)
	}
	plans := make(map[string]*Plan, len(newest))
	for issue, made := range newest {
		plans[issue] = &made.Plan
	}
	return plans, nil
}

// PlanOfIssue answers the plan id of issue as its node holds it, and false where issue holds no
// plan of that id: none was written under it, or it is the plan of another issue. id is a plan's id
// in its canonical spelling, as PutPlan stores it. It reads the one node row by its key.
func PlanOfIssue(ctx context.Context, q store.Queryer, issue, id string) (Plan, bool, error) {
	rows, err := q.Query(ctx, `
		select attributes from workflow_nodes where kind = '`+KindPlan+`' and id = $1
	`, id)
	if err != nil {
		return Plan{}, false, fmt.Errorf("read plan %s of %s: %w", id, issue, err)
	}
	attributes, err := pgx.CollectOneRow(rows, pgx.RowTo[[]byte])
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Plan{}, false, nil
	case err != nil:
		return Plan{}, false, fmt.Errorf("read plan %s of %s: %w", id, issue, err)
	}
	plan, err := planFrom(id, attributes)
	switch {
	case err != nil:
		return Plan{}, false, err
	case plan.Issue != issue:
		return Plan{}, false, nil
	}
	return plan, true, nil
}

// MadePlan is a plan with a moment: when its node was made in ProjectPlans, and when its version
// was written in IssuesPlans. The moment picks between two plans of one generation (compare).
type MadePlan struct {
	Plan Plan
	Made time.Time
}

// newerThan answers whether candidate is newer than held (nil for none), in compare's order.
func (candidate MadePlan) newerThan(held *MadePlan) bool {
	return held == nil || candidate.compare(*held) > 0
}

// compare orders candidate before other when it is older: of a lower generation, or of the same
// generation and made earlier, or made at the same moment with the smaller id, so a read picks
// one plan whatever order the rows came in.
func (candidate MadePlan) compare(other MadePlan) int {
	return cmp.Or(cmp.Compare(candidate.Plan.Generation, other.Plan.Generation), candidate.Made.Compare(other.Made),
		cmp.Compare(candidate.Plan.ID, other.Plan.ID))
}

// IssuePlans is what IssuesPlans answers of one issue: each version of the plan of each of its
// runs, oldest first.
// The newest plan node can differ from the newest version because they use different write times.
type IssuePlans struct {
	Versions           []MadePlan
	newest             *MadePlan
	latestByGeneration map[int64]*MadePlan
	selectedAt         time.Time
}

// SelectedPlan returns the same plan node NewestPlan would read for the issue. Made dates
// that node's creation, or the later selection of a default plan that passed over an owner's plan.
func (plans IssuePlans) SelectedPlan() *MadePlan {
	if plans.newest == nil {
		return nil
	}
	selected := *plans.newest
	selected.Made = plans.selectedAt
	return &selected
}

// IssuesPlans answers, by issue, each version of the plan of each run of each issue of keys, with
// the moment that version's write made it, oldest first in compare's order. One run keeps one plan node, whose made_at is its first
// write's, and a later version replaces the node's tasks whole (planFact); every write of the
// tasks appends a value tuple of them, stamped with the write's moment (putNode). So each version
// is read from its tuple, with its document version from the tuple the same write appended. An
// issue Legion never ran answers none.
//
// It answers each `part_of` tuple of a plan node into an issue of keys (workflow_tuples_inbound,
// whose predicate the literal to_kind implies) with its node's row and each of the node's `tasks`
// and `version` value tuples (workflow_tuples_values, keyed by the node and the two literal kinds),
// or one row with no tuple for a node that holds neither, each tuple's value cast to what it holds.
// Go pairs a `tasks` tuple with the `version` tuples of its moment (pairedVersions): a join of the
// two in the statement read a node's `version` tuples once for each of its `tasks` tuples, and a
// join of them through common table expressions made the planner scan an expression again for each
// row.
//
// Its bound, in rows read: of workflow_tuples, the `part_of` tuples of the issues' plan nodes
// (one for each node answered) and each answered node's `tasks` and `version` tuples once; of
// workflow_nodes, one row for each node answered, by its key.
func IssuesPlans(ctx context.Context, q store.Queryer, keys []string) (map[string]IssuePlans, error) {
	rows, err := q.Query(ctx, `
		select t.seq, t.to_id, n.id, n.attributes, n.made_at,
			case when v.kind = '`+AttributeTasks+`' then v.to_id::jsonb end,
			case when v.kind = '`+AttributeVersion+`' then v.to_id::bigint end,
			v.at
		from workflow_tuples t join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		left join workflow_tuples v on v.from_kind = n.kind and v.from_id = n.id
			and v.kind in ('`+AttributeTasks+`', '`+AttributeVersion+`') and v.to_kind = '`+KindValue+`' and v.asserted
		where t.to_kind = '`+KindIssue+`' and t.to_id = any($1) and t.kind = '`+RelationPartOf+`'
			and t.from_kind = '`+KindPlan+`' and t.asserted
	`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the plans of %d issues: %w", len(keys), err)
	}
	defer rows.Close()
	nodes := map[int64]*planNode{}
	for rows.Next() {
		var part int64
		var issue, id string
		var attributes, tasks []byte
		var made time.Time
		var version pgtype.Int8
		var at pgtype.Timestamptz
		if err := rows.Scan(&part, &issue, &id, &attributes, &made, &tasks, &version, &at); err != nil {
			return nil, fmt.Errorf("read the plans of %d issues: %w", len(keys), err)
		}
		node := nodes[part]
		if node == nil {
			plan, err := planFrom(id, attributes)
			if err != nil {
				return nil, err
			}
			node = &planNode{issue: issue, plan: plan, made: made}
			nodes[part] = node
		}
		switch {
		case tasks != nil:
			var steps []storedPlanTask
			if err := json.Unmarshal(tasks, &steps); err != nil {
				return nil, fmt.Errorf("decode the tasks of plan %s: %w", id, err)
			}
			node.tasks = append(node.tasks, tasksTuple{tasks: restorePlanTasks(steps), at: at.Time})
		case version.Valid:
			node.versions = append(node.versions, versionTuple{version: int(version.Int64), at: at.Time})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the plans of %d issues: %w", len(keys), err)
	}
	plans := map[string]IssuePlans{}
	for _, node := range nodes {
		held := plans[node.issue]
		held.Versions = node.pairedVersions(held.Versions)
		if held.latestByGeneration == nil {
			held.latestByGeneration = make(map[int64]*MadePlan)
		}
		candidate := MadePlan{Plan: node.plan, Made: node.made}
		generation := candidate.Plan.Generation
		if candidate.newerThan(held.latestByGeneration[generation]) {
			held.latestByGeneration[generation] = &candidate
		}
		if candidate.newerThan(held.newest) {
			held.newest = &candidate
			held.selectedAt = node.selectionAt()
		}
		plans[node.issue] = held
	}
	for _, held := range plans {
		slices.SortFunc(held.Versions, MadePlan.compare)
	}
	return plans, nil
}

type planNode struct {
	issue    string
	plan     Plan
	made     time.Time
	tasks    []tasksTuple
	versions []versionTuple
}

func (node *planNode) selectionAt() time.Time {
	selected := node.made
	if node.plan.Document == nil {
		var heldOwner bool
		for _, version := range node.versions {
			if version.version != 0 {
				heldOwner = true
			} else if heldOwner {
				selected, heldOwner = version.at, false
			}
		}
	}
	return selected.UTC()
}

// tasksTuple is one `tasks` value tuple of a plan node: the tasks one write gave it, and the
// moment of that write.
type tasksTuple struct {
	tasks []PlanTask
	at    time.Time
}

// versionTuple is one `version` value tuple of a plan node: the document version one write gave
// it, and the moment of that write.
type versionTuple struct {
	version int
	at      time.Time
}

// pairedVersions appends to versions each version of node's plan: one for each `tasks` tuple and
// `version` tuple of one moment, one for a `tasks` tuple with no `version` tuple at its moment,
// none for a `version` tuple with no `tasks` tuple at its moment, and, for a node with no `tasks`
// tuple, one from the node's row at its made_at. A version holds the node's row with the tasks of
// its `tasks` tuple and the document version of its `version` tuple, and none of either where it
// has no such tuple: the row's own are its newest write's, and would give an older version the
// newest's. A version names the row's document only with a document version of its own, from 1,
// as PlanDocument holds: a version of the default plan, which names no document, names none after
// the node takes an owner's document.
func (node *planNode) pairedVersions(versions []MadePlan) []MadePlan {
	document := node.plan.Document
	base := node.plan
	base.Tasks, base.Document = nil, nil
	if len(node.tasks) == 0 {
		return append(versions, MadePlan{Plan: base, Made: node.made.UTC()})
	}
	byMoment := func(tuple versionTuple, at time.Time) int { return tuple.at.Compare(at) }
	slices.SortFunc(node.versions, func(left, right versionTuple) int { return left.at.Compare(right.at) })
	for _, tasks := range node.tasks {
		plan := base
		plan.Tasks = tasks.tasks
		first, paired := slices.BinarySearchFunc(node.versions, tasks.at, byMoment)
		if !paired {
			versions = append(versions, MadePlan{Plan: plan, Made: tasks.at.UTC()})
			continue
		}
		for _, tuple := range node.versions[first:] {
			if !tuple.at.Equal(tasks.at) {
				break
			}
			versioned := plan
			if document != nil && tuple.version > 0 {
				versioned.Document = &PlanDocument{ArtifactID: document.ArtifactID, Version: tuple.version}
			}
			versions = append(versions, MadePlan{Plan: versioned, Made: tasks.at.UTC()})
		}
	}
	return versions
}
