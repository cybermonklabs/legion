package workflowstore

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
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
	Versions   []MadePlan
	newest     *MadePlan
	selectedAt time.Time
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
// write's, and a later version replaces the node's source, document and tasks (planFact); every write of
// them appends a value tuple of each, stamped with the write's moment (putNode). So each version
// is read from its `tasks` tuple, with its document version from the tuple the same write appended, and
// with the source and the document the node held at that moment. An issue Legion never ran answers none.
//
// It answers each `part_of` tuple of a plan node into an issue of keys (workflow_tuples_inbound,
// whose predicate the literal to_kind implies) with its node's row and each of the node's value
// tuples of planVersionKinds (workflow_tuples_values, keyed by the node and the kind),
// or one row with no tuple for a node that holds none.
// Go pairs a `tasks` tuple with the `version` tuples of its moment (pairedVersions): a join of the
// two in the statement read a node's `version` tuples once for each of its `tasks` tuples, and a
// join of them through common table expressions made the planner scan an expression again for each
// row.
//
// Its bound, in rows read: of workflow_tuples, the `part_of` tuples of the issues' plan nodes
// (one for each node answered) and each answered node's tuples of planVersionKinds once; of
// workflow_nodes, one row for each node answered, by its key.
func IssuesPlans(ctx context.Context, q store.Queryer, keys []string) (map[string]IssuePlans, error) {
	rows, err := q.Query(ctx, `
		select t.seq, t.to_id, n.id, n.attributes, n.made_at, v.seq, v.kind, v.to_id, v.at
		from workflow_tuples t join workflow_nodes n on n.kind = t.from_kind and n.id = t.from_id
		left join workflow_tuples v on v.from_kind = n.kind and v.from_id = n.id
			and v.kind in `+planVersionKinds+` and v.to_kind = '`+KindValue+`' and v.asserted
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
		var attributes []byte
		var made time.Time
		var tuple scannedPlanTuple
		if err := rows.Scan(&part, &issue, &id, &attributes, &made, &tuple.seq, &tuple.kind, &tuple.value, &tuple.at); err != nil {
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
		node.history.add(tuple)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the plans of %d issues: %w", len(keys), err)
	}
	plans := map[string]IssuePlans{}
	for _, node := range nodes {
		node.history.sort()
		versions, err := node.pairedVersions()
		if err != nil {
			return nil, err
		}
		held := plans[node.issue]
		held.Versions = append(held.Versions, versions...)
		if candidate := (MadePlan{Plan: node.plan, Made: node.made}); candidate.newerThan(held.newest) {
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
	issue   string
	plan    Plan
	made    time.Time
	history planHistory
}

func (node *planNode) selectionAt() time.Time {
	selected := node.made
	if node.plan.Document == nil {
		var heldOwner bool
		for _, version := range node.history[AttributeVersion] {
			if version.value != "0" {
				heldOwner = true
			} else if heldOwner {
				selected, heldOwner = version.at, false
			}
		}
	}
	return selected.UTC()
}

const planDocumentKinds = `('` + AttributeArtifactID + `', '` + AttributeVersion + `')`

const planVersionKinds = `('` + AttributeTasks + `', '` + AttributeVersion + `', '` + AttributeArtifactID + `', '` + AttributeSource + `')`

type planTuple struct {
	seq   int64
	value string
	at    time.Time
}

type scannedPlanTuple struct {
	seq         pgtype.Int8
	kind, value pgtype.Text
	at          pgtype.Timestamptz
}

type planHistory map[string][]planTuple

func (history *planHistory) add(tuple scannedPlanTuple) {
	if !tuple.seq.Valid {
		return
	}
	if *history == nil {
		*history = planHistory{}
	}
	(*history)[tuple.kind.String] = append((*history)[tuple.kind.String], planTuple{tuple.seq.Int64, tuple.value.String, tuple.at.Time})
}

func (history planHistory) sort() {
	for _, tuples := range history {
		slices.SortFunc(tuples, func(left, right planTuple) int {
			return cmp.Or(left.at.Compare(right.at), cmp.Compare(left.seq, right.seq))
		})
	}
}

func (history planHistory) heldAt(kind string, at time.Time) string {
	var held string
	for _, tuple := range history[kind] {
		if tuple.at.After(at) {
			break
		}
		held = tuple.value
	}
	return held
}

func (history planHistory) documentOf(version planTuple) (*PlanDocument, error) {
	artifact := history.heldAt(AttributeArtifactID, version.at)
	if artifact == "" {
		return nil, nil
	}
	number, err := strconv.Atoi(version.value)
	if err != nil {
		return nil, fmt.Errorf("decode the version %q of a plan: %w", version.value, err)
	}
	return &PlanDocument{ArtifactID: artifact, Version: number}, nil
}

// pairedVersions answers each version of node's plan: one for each `tasks` tuple and
// `version` tuple of one moment, one for a `tasks` tuple with no `version` tuple at its moment,
// none for a `version` tuple with no `tasks` tuple at its moment, and, for a node with no `tasks`
// tuple, one from the node's row at its made_at. A version holds the node's row with the tasks of
// its `tasks` tuple, the document version of its `version` tuple, and the source and the document that
// the tuples gave the node by its moment: the row's own are its newest write's, and would give an
// older version the newest's. A plan with no document holds no document version.
func (node *planNode) pairedVersions() ([]MadePlan, error) {
	base := node.plan
	base.Tasks = nil
	if base.Document != nil {
		base.Document = &PlanDocument{ArtifactID: base.Document.ArtifactID}
	}
	if len(node.history[AttributeTasks]) == 0 {
		return []MadePlan{{Plan: base, Made: node.made.UTC()}}, nil
	}
	var versions []MadePlan
	for _, tasks := range node.history[AttributeTasks] {
		plan := base
		var stored []storedPlanTask
		if err := json.Unmarshal([]byte(tasks.value), &stored); err != nil {
			return nil, fmt.Errorf("decode the tasks of plan %s: %w", plan.ID, err)
		}
		plan.Tasks = restorePlanTasks(stored)
		plan.Source, plan.Document = node.history.heldAt(AttributeSource, tasks.at), nil
		if artifact := node.history.heldAt(AttributeArtifactID, tasks.at); artifact != "" {
			plan.Document = &PlanDocument{ArtifactID: artifact}
		}
		paired := false
		for _, version := range node.history[AttributeVersion] {
			if !version.at.Equal(tasks.at) {
				continue
			}
			document, err := node.history.documentOf(version)
			if err != nil {
				return nil, fmt.Errorf("read the versions of plan %s: %w", plan.ID, err)
			}
			versioned := plan
			versioned.Document, paired = document, true
			versions = append(versions, MadePlan{Plan: versioned, Made: tasks.at.UTC()})
		}
		if !paired {
			versions = append(versions, MadePlan{Plan: plan, Made: tasks.at.UTC()})
		}
	}
	return versions, nil
}
