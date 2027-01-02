package workflowstore

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// QualifiedNeedEdge is one stored qualified plan need into another issue: a task of Waiter's
// selected task-form plan needs Target, or a task of Target. It is the edge the wait graph
// (NewDependencyGraph) follows from that task (taskPrerequisites), so a reader that answers
// what an issue waits on, or what waits on it, answers it beside the issue's blocked_by links.
type QualifiedNeedEdge struct {
	Waiter    string // issue whose selected task-form plan holds the need
	Task      string // waiting task's key (PlanTask.TaskKey())
	Target    string // issue the need names; never Waiter
	Reference string // TaskNeed.Reference as stored
}

// newestPlanOf selects, for each issue the set names, the plan NewestPlan answers for it: of the
// plan nodes `part_of` the issue, the highest generation, then the one made last, then the
// greatest id in byte order (MadePlan.compare). Like DependencyGraph.load, it reads the plan
// of an issue whose row exists alone. A plan that holds a qualified need is a task-form plan
// (taskPlan), so the edges read from it are the ones the wait graph reads.
func newestPlanOf(set string) string {
	return `newest as (
		select distinct on (t.to_id) t.to_id as issue, n.attributes
		from graph_tuples t
		join graph_nodes n on n.kind = t.from_kind and n.id = t.from_id
		join issues i on i.key = t.to_id
		where t.to_kind = '` + KindIssue + `' and t.to_id = any(` + set + `) and t.kind = '` + RelationPartOf + `'
			and t.from_kind = '` + KindPlan + `' and t.asserted
		order by t.to_id, coalesce((n.attributes->>'generation')::bigint, 0) desc, n.made_at desc, n.id collate "C" desc
	)`
}

// qualifiedNeedEdges answers each qualified need into another issue held by a newest plan, its
// task named by PlanTask.TaskKey (slot key, else block id, else `default/<id>`), in
// QualifiedNeedEdge's order: waiter, target, task, reference, each in byte order.
func qualifiedNeedEdges(filter string) string {
	return `
	select waiter, task, target, reference from (
		select newest.issue as waiter,
		       coalesce(nullif(task.value->>'slot_key', ''), nullif(task.value->>'block_id', ''), 'default/' || (task.value->>'id'), '') as task,
		       need.value->>'issue' as target, coalesce(need.value->>'reference', '') as reference
		from newest
		cross join lateral jsonb_array_elements(case when jsonb_typeof(newest.attributes->'tasks') = 'array'
			then newest.attributes->'tasks' else '[]'::jsonb end) task(value)
		cross join lateral jsonb_array_elements(case when jsonb_typeof(task.value->'qualified_needs') = 'array'
			then task.value->'qualified_needs' else '[]'::jsonb end) need(value)
		where need.value->>'issue' <> newest.issue` + filter + `
	) edge
	order by waiter collate "C", target collate "C", task collate "C", reference collate "C"`
}

// plansHolding selects the id of each plan node whose attributes meet condition, an operator and its
// operand, by the index on those attributes. Its `offset 0` keeps the search a step of its own for
// each row beside it: in one join with the facts, PostgreSQL expects few plans behind those of
// issues, starts there and reads every plan.
func plansHolding(condition string) string {
	return `(
		  select n.id from graph_nodes n
		  where n.kind = '` + KindPlan + `' and n.attributes ` + condition + `
		  offset 0
		)`
}

// planNeeding is the attributes of a plan with a task that needs issue, the SQL of a key, or one of
// its tasks.
func planNeeding(issue string) string {
	return `jsonb_build_object('tasks', jsonb_build_array(jsonb_build_object(
		      'qualified_needs', jsonb_build_array(jsonb_build_object('issue', ` + issue + `)))))`
}

// QualifiedNeedsOfStatement reads QualifiedNeedsOf in one statement: $1 is the waiters (text[]);
// its columns are waiter, task, target and reference, in QualifiedNeedEdge's order. A caller that
// queues it in a batch reads its rows with ScanQualifiedNeedEdges.
var QualifiedNeedsOfStatement = `with ` + newestPlanOf("$1::text[]") + qualifiedNeedEdges("")

// QualifiedNeedsIntoStatement reads QualifiedNeedsInto in one statement: $1 is the targets
// (text[]); the same columns and order as QualifiedNeedsOfStatement. It finds the issues whose
// plans name a target as DependentTaskPlans does (plansHolding), then reads each one's newest plan
// alone. It searches once for each target, and then reads each plan's issue by the plan's id:
// PostgreSQL guesses that each target is named by a hundredth of all plans, and for a guess that
// large it would start parallel workers and read the issue of every plan. Its own `offset 0` and the
// one of plansHolding hold it to that order: without them it is free to join all plans at once.
var QualifiedNeedsIntoStatement = `with waiters as (
		select distinct membership.to_id as issue
		from unnest($1::text[]) target(key)
		cross join lateral ` + plansHolding("@> "+planNeeding("target.key")) + ` naming
		cross join lateral (
		  select t.to_id from graph_tuples t
		  where t.from_kind = '` + KindPlan + `' and t.from_id = naming.id and t.to_kind = '` + KindIssue + `'
		    and t.kind = '` + RelationPartOf + `' and t.asserted
		  offset 0
		) membership
	), ` + newestPlanOf("array(select issue from waiters)") +
	qualifiedNeedEdges(` and need.value->>'issue' = any($1::text[])`)

// ScanQualifiedNeedEdges collects the rows of QualifiedNeedsOfStatement or
// QualifiedNeedsIntoStatement.
func ScanQualifiedNeedEdges(rows pgx.Rows) ([]QualifiedNeedEdge, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (QualifiedNeedEdge, error) {
		var edge QualifiedNeedEdge
		err := row.Scan(&edge.Waiter, &edge.Task, &edge.Target, &edge.Reference)
		return edge, err
	})
}

// QualifiedNeedsOf returns the needs into other issues held by the selected plans of waiters,
// sorted by Waiter, Target, Task. The selected plan is the one DependencyGraph reads
// (NewestPlans), and the edges are the qualified needs its taskPrerequisites follows.
func QualifiedNeedsOf(ctx context.Context, q store.Queryer, waiters []string) ([]QualifiedNeedEdge, error) {
	if len(waiters) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, QualifiedNeedsOfStatement, waiters)
	if err != nil {
		return nil, err
	}
	return ScanQualifiedNeedEdges(rows)
}

// QualifiedNeedsInto returns the needs into targets held by other issues' selected plans, same
// order as QualifiedNeedsOf.
func QualifiedNeedsInto(ctx context.Context, q store.Queryer, targets []string) ([]QualifiedNeedEdge, error) {
	if len(targets) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, QualifiedNeedsIntoStatement, targets)
	if err != nil {
		return nil, err
	}
	return ScanQualifiedNeedEdges(rows)
}
