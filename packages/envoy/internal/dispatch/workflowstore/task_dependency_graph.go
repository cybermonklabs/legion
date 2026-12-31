package workflowstore

import (
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/treelocks"
)

type TaskNeed = model.TaskNeed
type TaskDependencyResult = model.TaskDependencyResult

// DependentTaskPlans reads the selected plans that name the source issue, its tasks, or its delegation.
func DependentTaskPlans(ctx context.Context, q store.Queryer, source string) ([]Plan, error) {
	rows, err := q.Query(ctx, `
		select distinct membership.to_id
		from workflow_nodes n join workflow_tuples membership
		  on membership.from_kind = n.kind and membership.from_id = n.id
		where n.kind = '`+KindPlan+`' and membership.to_kind = '`+KindIssue+`'
		  and membership.kind = '`+RelationPartOf+`' and membership.asserted
		  and (
		    n.attributes @> jsonb_build_object('tasks', jsonb_build_array(jsonb_build_object(
		        'qualified_needs', jsonb_build_array(jsonb_build_object('issue', $1::text)))))
		    or n.attributes @> jsonb_build_object('tasks', jsonb_build_array(jsonb_build_object('child_issue', $1::text)))
		  )
		order by membership.to_id`, source)
	if err != nil {
		return nil, err
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var plans []Plan
	for _, key := range issues {
		current, err := NewestPlan(ctx, q, key)
		if err != nil {
			return nil, err
		}
		if current.TaskForm() && slices.ContainsFunc(current.Tasks, func(task PlanTask) bool {
			return task.ChildIssue == source || slices.ContainsFunc(task.QualifiedNeeds, func(need TaskNeed) bool { return need.Issue == source })
		}) {
			plans = append(plans, *current)
		}
	}
	return plans, nil
}

func DependentTaskPlanIssueKeys(ctx context.Context, q store.Queryer, source string) ([]string, error) {
	plans, err := DependentTaskPlans(ctx, q, source)
	if err != nil {
		return nil, err
	}
	issues := make([]string, len(plans))
	for i, plan := range plans {
		issues[i] = plan.Issue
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
	neededTaskResult
	neededTaskDelivery
)

// DependencyNode names a milestone on an issue or on one original task occurrence.
type DependencyNode struct {
	Issue     string
	TaskKey   string
	Milestone DependencyMilestone
}

// DependencyGraph reads plans and issue links, the issues of one level of a walk together. A need
// for a task of another issue is resolved in the level that loads that issue, so that the holder
// is asked for the issue before its plan is read.
type DependencyGraph struct {
	q      store.Queryer
	holder treelocks.Holder
	issues map[string]*dependencyIssue
}

type dependencyIssue struct {
	plan     *Plan
	parent   string
	children []string
	blockers []string
}

// NewDependencyGraph answers a graph that asks holder for the issues of a level before it reads
// them. A nil holder reads without locks.
func NewDependencyGraph(q store.Queryer, holder treelocks.Holder) *DependencyGraph {
	return &DependencyGraph{q: q, holder: holder, issues: make(map[string]*dependencyIssue)}
}

func (g *DependencyGraph) load(ctx context.Context, keys []string) error {
	loaded := make(map[string]*dependencyIssue)
	var unread []string
	for _, key := range keys {
		if g.issues[key] == nil && loaded[key] == nil {
			loaded[key] = &dependencyIssue{}
			unread = append(unread, key)
		}
	}
	if len(unread) == 0 {
		return nil
	}
	if err := g.hold(ctx, unread); err != nil {
		return err
	}
	rows, err := g.q.Query(ctx, `
		select i.key, coalesce(i.parent_key, ''),
		       array(select child.key from issues child where child.parent_key = i.key order by child.key),
		       array(select l.target_key from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by' order by l.target_key)
		from issues i where i.key = any($1)`, unread)
	if err != nil {
		return err
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var key string
		var issue dependencyIssue
		err := row.Scan(&key, &issue.parent, &issue.children, &issue.blockers)
		loaded[key] = &issue
		return key, err
	})
	if err != nil {
		return err
	}
	if err := g.hold(ctx, found); err != nil {
		return err
	}
	plans, err := NewestPlans(ctx, g.q, found)
	if err != nil {
		return err
	}
	for key, plan := range plans {
		loaded[key].plan = plan
	}
	maps.Copy(g.issues, loaded)
	return nil
}

func (g *DependencyGraph) hold(ctx context.Context, issues []string) error {
	if g.holder == nil {
		return nil
	}
	return g.holder.Hold(ctx, issues)
}

func issueMilestone(issue string, milestone DependencyMilestone) DependencyNode {
	return DependencyNode{Issue: issue, Milestone: milestone}
}

func taskMilestone(issue string, task PlanTask, milestone DependencyMilestone) DependencyNode {
	return DependencyNode{Issue: issue, TaskKey: task.TaskKey(), Milestone: milestone}
}

func (g *DependencyGraph) resolve(node DependencyNode) (DependencyNode, bool) {
	if node.Milestone != neededTaskResult && node.Milestone != neededTaskDelivery {
		return node, true
	}
	plan := g.issues[node.Issue].plan
	producer := plan.TaskByKey(node.TaskKey)
	if producer == nil {
		return DependencyNode{}, false
	}
	milestone := TaskResult
	if node.Milestone == neededTaskDelivery && plan.SeparatelyMerges(*producer) {
		milestone = TaskDelivery
	}
	return taskMilestone(plan.Issue, *producer, milestone), true
}

func (g *DependencyGraph) prerequisites(node DependencyNode) []DependencyNode {
	issue := g.issues[node.Issue]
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
			return nil
		}
		task := plan.TaskByKey(node.TaskKey)
		if task == nil {
			return nil
		}
		if node.Milestone == TaskResult {
			return taskPrerequisites(plan, *task)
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
	return inputs
}

func taskPrerequisites(plan *Plan, task PlanTask) []DependencyNode {
	inputs := []DependencyNode{issueMilestone(plan.Issue, IssueStart)}
	if task.ChildIssue != "" {
		inputs = append(inputs, issueMilestone(task.ChildIssue, IssueClose))
	}
	needsDelivery := !task.Checking() && !task.Joins()
	addTask := func(producer PlanTask, ready bool) {
		milestone := TaskResult
		if !ready && needsDelivery && plan.SeparatelyMerges(producer) {
			milestone = TaskDelivery
		}
		inputs = append(inputs, taskMilestone(plan.Issue, producer, milestone))
	}
	for _, id := range taskNeeds(task) {
		if producer := plan.taskByID(id); producer != nil {
			addTask(*producer, false)
		}
	}
	for _, id := range task.Attests {
		if producer := plan.taskByID(id); producer != nil {
			addTask(*producer, true)
		}
	}
	for _, need := range task.QualifiedNeeds {
		milestone := neededTaskResult
		switch {
		case need.TaskKey == "":
			milestone = IssueDelivery
		case needsDelivery:
			milestone = neededTaskDelivery
		}
		inputs = append(inputs, DependencyNode{Issue: need.Issue, TaskKey: need.TaskKey, Milestone: milestone})
	}
	return inputs
}

// JoinedAttestationTask finds the producer that can join the plan's attested tasks.
func (g *DependencyGraph) JoinedAttestationTask(ctx context.Context, plan *Plan, attested, needed []string) (string, error) {
	return selectAttestationJoin(attested, needed, func(id string) (map[string]bool, error) {
		start := plan.taskByID(id)
		if start == nil || !start.ProducesWork() {
			return nil, nil
		}
		seen := make(map[DependencyNode]bool)
		if err := g.visitAttestationNeeds(ctx, plan, plan, *start, seen); err != nil {
			return nil, err
		}
		reached := make(map[string]bool, len(seen))
		for _, task := range plan.Tasks {
			if seen[taskMilestone(plan.Issue, task, TaskResult)] {
				reached[task.ID] = true
			}
		}
		return reached, nil
	})
}

func selectAttestationJoin(attested, needed []string, reach func(string) (map[string]bool, error)) (string, error) {
	for _, group := range [][]string{attested, needed} {
		covering := make(map[string]map[string]bool)
		for _, candidate := range group {
			reached, err := reach(candidate)
			if err != nil {
				return "", err
			}
			if !slices.ContainsFunc(attested, func(input string) bool { return !reached[input] }) {
				covering[candidate] = reached
			}
		}
		if len(covering) == 0 {
			continue
		}
		for candidate, reached := range covering {
			if !slices.ContainsFunc(slices.Collect(maps.Keys(covering)), func(other string) bool { return !reached[other] }) {
				return candidate, nil
			}
		}
		return "", nil
	}
	return "", nil
}

func (g *DependencyGraph) visitAttestationNeeds(ctx context.Context, root, plan *Plan, task PlanTask, seen map[DependencyNode]bool) error {
	node := taskMilestone(plan.Issue, task, TaskResult)
	if seen[node] {
		return nil
	}
	seen[node] = true
	for _, id := range taskNeeds(task) {
		if input := plan.taskByID(id); input != nil {
			if err := g.visitAttestationNeeds(ctx, root, plan, *input, seen); err != nil {
				return err
			}
		}
	}
	for _, need := range task.QualifiedNeeds {
		if need.TaskKey == "" {
			continue
		}
		target := root
		if need.Issue != root.Issue {
			if err := g.load(ctx, []string{need.Issue}); err != nil {
				return err
			}
			target = g.issues[need.Issue].plan
		}
		if input := target.TaskByKey(need.TaskKey); input != nil {
			if err := g.visitAttestationNeeds(ctx, root, target, *input, seen); err != nil {
				return err
			}
		}
	}
	return nil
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
		issues := make([]string, len(frontier))
		for i, at := range frontier {
			issues[i] = at.to.Issue
		}
		if err := g.load(ctx, issues); err != nil {
			return nil, err
		}
		var next []step
		for len(frontier) != 0 {
			last := len(frontier) - 1
			at := frontier[last]
			frontier = frontier[:last]
			node, exists := g.resolve(at.to)
			if !exists {
				continue
			}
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
			for _, input := range g.prerequisites(node) {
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

// ReadAll reads what Path from the same sources can read, whatever its goal. It ends without an
// error where Path refuses a walk past maxIssueLinks; math.MaxInt sets no limit.
func (g *DependencyGraph) ReadAll(ctx context.Context, sources []DependencyNode, maxIssueLinks int) error {
	_, err := g.Path(ctx, sources, DependencyNode{}, maxIssueLinks)
	if errors.Is(err, ErrDependencyPathDepth) {
		return nil
	}
	return err
}

// PlanCycle returns a cycle through the changed plan's own milestones. It first reads all that
// they wait on, with no limit of issue links and with plan in the place of the stored plan.
func (g *DependencyGraph) PlanCycle(ctx context.Context, plan *Plan) ([]DependencyNode, error) {
	if err := g.load(ctx, []string{plan.Issue}); err != nil {
		return nil, err
	}
	issue := g.issues[plan.Issue]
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
	if err := g.ReadAll(ctx, roots, math.MaxInt); err != nil {
		return nil, err
	}
	seen := make(map[DependencyNode]bool)
	active := make(map[DependencyNode]int)
	var path []DependencyNode
	var visit func(DependencyNode) []DependencyNode
	visit = func(node DependencyNode) []DependencyNode {
		if index, ok := active[node]; ok {
			return append(slices.Clone(path[index:]), node)
		}
		if seen[node] {
			return nil
		}
		seen[node] = true
		active[node] = len(path)
		path = append(path, node)
		for _, need := range g.prerequisites(node) {
			if input, exists := g.resolve(need); exists {
				if cycle := visit(input); len(cycle) > 0 {
					return cycle
				}
			}
		}
		path = path[:len(path)-1]
		delete(active, node)
		return nil
	}
	for _, root := range roots {
		if cycle := visit(root); len(cycle) > 0 {
			return cycle, nil
		}
	}
	return nil, nil
}

func IsQualifiedNeed(reference string) bool {
	return strings.HasPrefix(reference, "dispatch://")
}
