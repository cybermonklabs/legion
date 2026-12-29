package workflowstore

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type TaskNeed = model.TaskNeed
type TaskDependencyResult = model.TaskDependencyResult

// DependentTaskPlans reads the selected plans that name the source issue, its tasks, or its delegation.
func DependentTaskPlans(ctx context.Context, q store.Queryer, source string) ([]Plan, error) {
	plans, err := DependentTaskPlansOfSources(ctx, q, []string{source})
	return plans[source], err
}

// DependentTaskPlansOfSources reads selected plans for all sources with one candidate and one plan query.
func DependentTaskPlansOfSources(ctx context.Context, q store.Queryer, sources []string) (map[string][]Plan, error) {
	found := map[string][]Plan{}
	if len(sources) == 0 {
		return found, nil
	}
	rows, err := q.Query(ctx, `
		with sources(source) as (select distinct unnest($1::text[]))
		select distinct s.source collate "C", membership.to_id collate "C"
		from sources s join workflow_nodes n on n.kind = '`+KindPlan+`'
		join workflow_tuples membership on membership.from_kind = n.kind and membership.from_id = n.id
		where membership.to_kind = '`+KindIssue+`'
		  and membership.kind = '`+RelationPartOf+`' and membership.asserted
		  and (
		    n.attributes @> jsonb_build_object('tasks', jsonb_build_array(jsonb_build_object(
		        'qualified_needs', jsonb_build_array(jsonb_build_object('issue', s.source)))))
		    or n.attributes @> jsonb_build_object('tasks', jsonb_build_array(jsonb_build_object('child_issue', s.source)))
		  )
		order by 1, 2`, sources)
	if err != nil {
		return nil, err
	}
	candidates := map[string][]string{}
	issues := map[string]struct{}{}
	var source, issue string
	if _, err := pgx.ForEachRow(rows, []any{&source, &issue}, func() error {
		candidates[source] = append(candidates[source], issue)
		issues[issue] = struct{}{}
		return nil
	}); err != nil {
		return nil, err
	}
	current, err := NewestPlans(ctx, q, slices.Sorted(maps.Keys(issues)))
	if err != nil {
		return nil, err
	}
	for source, keys := range candidates {
		for _, key := range keys {
			plan := current[key]
			if plan.TaskForm() && slices.ContainsFunc(plan.Tasks, func(task PlanTask) bool {
				return task.ChildIssue == source || slices.ContainsFunc(task.QualifiedNeeds, func(need TaskNeed) bool { return need.Issue == source })
			}) {
				found[source] = append(found[source], *plan)
			}
		}
	}
	return found, nil
}

// DependentTaskPlanIssueKeysOfSources names the selected dependent issues of each source.
func DependentTaskPlanIssueKeysOfSources(ctx context.Context, q store.Queryer, sources []string) (map[string][]string, error) {
	plans, err := DependentTaskPlansOfSources(ctx, q, sources)
	if err != nil {
		return nil, err
	}
	issues := make(map[string][]string, len(plans))
	for source, dependents := range plans {
		for _, plan := range dependents {
			issues[source] = append(issues[source], plan.Issue)
		}
	}
	return issues, nil
}

func (p *Plan) TaskByKey(key string) *PlanTask {
	if p != nil {
		for i := range p.Tasks {
			if task := &p.Tasks[i]; task.TaskKey() == key || task.BlockID != "" && task.BlockID == key {
				return task
			}
		}
	}
	return nil
}

func (p *Plan) taskByID(id string) *PlanTask {
	for i := range p.Tasks {
		if p.Tasks[i].ID == id {
			return &p.Tasks[i]
		}
	}
	return nil
}

func (p *Plan) SeparatelyMerges(task PlanTask) bool {
	if task.Merges != nil {
		return *task.Merges
	}
	if task.ChildIssue != "" || !task.ProducesWork() {
		return false
	}
	return !slices.ContainsFunc(p.Tasks, func(other PlanTask) bool {
		return other.ChildIssue == "" && other.ProducesWork() && (slices.Contains(taskNeeds(other), task.ID) ||
			slices.ContainsFunc(other.QualifiedNeeds, func(need TaskNeed) bool {
				return need.Issue == p.Issue && need.TaskKey == task.TaskKey()
			}))
	})
}

// DependencyMilestone distinguishes the points at which other work can proceed.
type DependencyMilestone uint8

const (
	IssueStart DependencyMilestone = iota
	IssueClose
	IssueDelivery
	TaskResult
	TaskDelivery
)

// DependencyNode names a milestone on an issue or on one original task occurrence.
type DependencyNode struct {
	Issue     string
	TaskKey   string
	Milestone DependencyMilestone
}

// DependencyGraph reads plans and issue links in the transaction that holds the dependency lock.
type DependencyGraph struct {
	q      store.Queryer
	issues map[string]*dependencyIssue
}

type dependencyIssue struct {
	plan     *Plan
	parent   string
	children []string
	blockers []string
}

func NewDependencyGraph(q store.Queryer) *DependencyGraph {
	return &DependencyGraph{q: q, issues: make(map[string]*dependencyIssue)}
}

func (g *DependencyGraph) issue(ctx context.Context, key string) (*dependencyIssue, error) {
	if issue, ok := g.issues[key]; ok {
		return issue, nil
	}
	var issue dependencyIssue
	err := g.q.QueryRow(ctx, `
		select coalesce(i.parent_key, ''),
		       array(select child.key from issues child where child.parent_key = i.key order by child.key),
		       array(select l.target_key from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by' order by l.target_key)
		from issues i where i.key = $1`, key).Scan(&issue.parent, &issue.children, &issue.blockers)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if err == nil {
		issue.plan, err = NewestPlan(ctx, g.q, key)
		if err != nil {
			return nil, err
		}
	}
	g.issues[key] = &issue
	return &issue, nil
}

func issueMilestone(issue string, milestone DependencyMilestone) DependencyNode {
	return DependencyNode{Issue: issue, Milestone: milestone}
}

func taskMilestone(issue string, task PlanTask, milestone DependencyMilestone) DependencyNode {
	return DependencyNode{Issue: issue, TaskKey: task.TaskKey(), Milestone: milestone}
}

func (g *DependencyGraph) prerequisites(ctx context.Context, node DependencyNode) ([]DependencyNode, error) {
	issue, err := g.issue(ctx, node.Issue)
	if err != nil {
		return nil, err
	}
	plan := issue.plan
	var inputs []DependencyNode
	start := issueMilestone(node.Issue, IssueStart)
	addTask := func(task PlanTask, milestone DependencyMilestone) {
		inputs = append(inputs, taskMilestone(node.Issue, task, milestone))
	}
	switch node.Milestone {
	case IssueStart:
		if issue.parent != "" {
			inputs = append(inputs, issueMilestone(issue.parent, IssueStart))
		}
		for _, blocker := range issue.blockers {
			inputs = append(inputs, issueMilestone(blocker, IssueDelivery))
		}
	case IssueClose:
		inputs = append(inputs, start)
		for _, child := range issue.children {
			inputs = append(inputs, issueMilestone(child, IssueClose))
		}
		if plan.TaskForm() {
			for _, task := range plan.Tasks {
				if plan.SeparatelyMerges(task) {
					addTask(task, TaskDelivery)
				} else {
					addTask(task, TaskResult)
				}
			}
		}
	case IssueDelivery:
		if plan.TaskForm() {
			for _, task := range plan.Tasks {
				if plan.SeparatelyMerges(task) {
					addTask(task, TaskDelivery)
				}
			}
		}
		if len(inputs) == 0 {
			inputs = append(inputs, issueMilestone(node.Issue, IssueClose))
		}
	case TaskResult, TaskDelivery:
		if !plan.TaskForm() {
			return nil, nil
		}
		task := plan.TaskByKey(node.TaskKey)
		if task == nil {
			return nil, nil
		}
		if node.Milestone == TaskResult {
			return g.taskPrerequisites(ctx, plan, *task)
		}
		addTask(*task, TaskResult)
		if plan.SeparatelyMerges(*task) {
			contributors := plan.mergeContributors(*task)
			for _, check := range plan.Tasks {
				if check.Checking() && slices.ContainsFunc(check.Attests, func(id string) bool { return contributors[id] }) {
					addTask(check, TaskResult)
				}
			}
		}
	}
	return inputs, nil
}

func (g *DependencyGraph) taskPrerequisites(ctx context.Context, plan *Plan, task PlanTask) ([]DependencyNode, error) {
	inputs := []DependencyNode{issueMilestone(plan.Issue, IssueStart)}
	if task.ChildIssue != "" {
		inputs = append(inputs, issueMilestone(task.ChildIssue, IssueClose))
	}
	needsDelivery := !task.Checking() && !task.Joins()
	addTask := func(producerPlan *Plan, producer PlanTask, ready bool) {
		milestone := TaskResult
		if !ready && needsDelivery && producerPlan.SeparatelyMerges(producer) {
			milestone = TaskDelivery
		}
		inputs = append(inputs, taskMilestone(producerPlan.Issue, producer, milestone))
	}
	for _, id := range taskNeeds(task) {
		if producer := plan.taskByID(id); producer != nil {
			addTask(plan, *producer, false)
		}
	}
	for _, id := range task.Attests {
		if producer := plan.taskByID(id); producer != nil {
			addTask(plan, *producer, true)
		}
	}
	for _, need := range task.QualifiedNeeds {
		if need.TaskKey == "" {
			inputs = append(inputs, issueMilestone(need.Issue, IssueDelivery))
			continue
		}
		source, err := g.issue(ctx, need.Issue)
		if err != nil {
			return nil, err
		}
		if producer := source.plan.TaskByKey(need.TaskKey); producer != nil {
			addTask(source.plan, *producer, false)
		}
	}
	return inputs, nil
}

func (p *Plan) mergeContributors(task PlanTask) map[string]bool {
	included := make(map[string]bool)
	var visit func(PlanTask)
	visit = func(held PlanTask) {
		if included[held.ID] {
			return
		}
		included[held.ID] = true
		for _, id := range taskNeeds(held) {
			if input := p.taskByID(id); input != nil && p.mergeIncludes(held, *input) {
				visit(*input)
			}
		}
		for _, need := range held.QualifiedNeeds {
			if need.Issue != p.Issue || need.TaskKey == "" {
				continue
			}
			if input := p.TaskByKey(need.TaskKey); input != nil && p.mergeIncludes(held, *input) {
				visit(*input)
			}
		}
	}
	visit(task)
	return included
}

func (p *Plan) mergeIncludes(consumer, input PlanTask) bool {
	return input.ProducesWork() && (consumer.Joins() || consumer.Checking() || !p.SeparatelyMerges(input))
}

var ErrDependencyPathDepth = errors.New("dependency path exceeds the issue link limit")

// Path returns the sequence of dependencies from one of the supplied milestones to goal.
func (g *DependencyGraph) Path(ctx context.Context, sources []DependencyNode, goal DependencyNode, maxIssueLinks int) ([]DependencyNode, error) {
	type step struct {
		from DependencyNode
		to   DependencyNode
	}
	parents := make(map[DependencyNode]DependencyNode)
	frontier := make([]step, 0, len(sources))
	for _, source := range sources {
		frontier = append(frontier, step{to: source})
	}
	for depth := 0; len(frontier) != 0; depth++ {
		var next []step
		for len(frontier) != 0 {
			last := len(frontier) - 1
			at := frontier[last]
			frontier = frontier[:last]
			node := at.to
			if _, seen := parents[node]; seen {
				continue
			}
			if depth > maxIssueLinks {
				return nil, ErrDependencyPathDepth
			}
			parents[node] = at.from
			if node == goal {
				var path []DependencyNode
				for entry := node; entry.Issue != ""; entry = parents[entry] {
					path = append(path, entry)
				}
				slices.Reverse(path)
				return path, nil
			}
			inputs, err := g.prerequisites(ctx, node)
			if err != nil {
				return nil, err
			}
			for _, input := range inputs {
				edge := step{from: node, to: input}
				if node.Issue == input.Issue {
					frontier = append(frontier, edge)
				} else {
					next = append(next, edge)
				}
			}
		}
		frontier = next
	}
	return nil, nil
}

// PlanCycle returns a cycle through the changed plan's own milestones.
func (g *DependencyGraph) PlanCycle(ctx context.Context, plan *Plan) ([]DependencyNode, error) {
	issue, err := g.issue(ctx, plan.Issue)
	if err != nil {
		return nil, err
	}
	selected := issue.plan
	issue.plan = plan
	defer func() { issue.plan = selected }()

	roots := []DependencyNode{issueMilestone(plan.Issue, IssueClose), issueMilestone(plan.Issue, IssueDelivery)}
	for _, task := range plan.Tasks {
		roots = append(roots, taskMilestone(plan.Issue, task, TaskResult))
		if plan.SeparatelyMerges(task) {
			roots = append(roots, taskMilestone(plan.Issue, task, TaskDelivery))
		}
	}
	seen := make(map[DependencyNode]bool)
	active := make(map[DependencyNode]int)
	var path []DependencyNode
	var visit func(DependencyNode) ([]DependencyNode, error)
	visit = func(node DependencyNode) ([]DependencyNode, error) {
		if index, ok := active[node]; ok {
			return append(slices.Clone(path[index:]), node), nil
		}
		if seen[node] {
			return nil, nil
		}
		seen[node] = true
		active[node] = len(path)
		path = append(path, node)
		inputs, err := g.prerequisites(ctx, node)
		if err != nil {
			return nil, err
		}
		for _, input := range inputs {
			if cycle, err := visit(input); err != nil || len(cycle) > 0 {
				return cycle, err
			}
		}
		path = path[:len(path)-1]
		delete(active, node)
		return nil, nil
	}
	for _, root := range roots {
		if cycle, err := visit(root); err != nil || len(cycle) > 0 {
			return cycle, err
		}
	}
	return nil, nil
}

func IsQualifiedNeed(reference string) bool {
	return strings.HasPrefix(reference, "dispatch://")
}
