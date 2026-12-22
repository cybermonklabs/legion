package api

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *server) readStepsOfIssue(ctx context.Context, key string) (model.IssueSteps, error) {
	r := stepsIssueReader{server: s, ctx: ctx, plans: map[string]workflowstore.IssuePlans{}, path: map[string]bool{}}
	bindings, err := workflowstore.BindingsOf(ctx, s.deps.Store.Pool, key)
	if err != nil {
		return model.IssueSteps{}, err
	}
	for _, b := range bindings {
		plans, err := r.plansOf(b.Parent)
		if err != nil {
			return model.IssueSteps{}, err
		}
		if b.PublishedTask(latestStepPlan(plans)) == nil {
			continue
		}
		if b.View {
			tasks, err := r.read(b.Parent, b.Task)
			return model.IssueSteps{Issue: key, WorkflowParent: b.Parent, Tasks: tasks}, err
		}
		tasks, err := r.read(key, "")
		if err != nil {
			return model.IssueSteps{}, err
		}
		ready, pending, err := s.subWorkflowProgress(ctx, b)
		return model.IssueSteps{Issue: key, WorkflowParent: b.Parent, WorkReady: ready, VerificationPending: pending, Tasks: tasks}, err
	}
	tasks, err := r.read(key, "")
	return model.IssueSteps{Issue: key, Tasks: tasks}, err
}

type stepsIssueReader struct {
	server *server
	ctx    context.Context
	plans  map[string]workflowstore.IssuePlans
	path   map[string]bool
}

func (r stepsIssueReader) plansOf(key string) (workflowstore.IssuePlans, error) {
	if held, ok := r.plans[key]; ok {
		return held, nil
	}
	plans, err := workflowstore.IssuesPlans(r.ctx, r.server.deps.Store.Pool, []string{key})
	if err != nil {
		return workflowstore.IssuePlans{}, err
	}
	r.plans[key] = plans[key]
	return plans[key], nil
}

func latestStepPlan(plans workflowstore.IssuePlans) *workflowstore.Plan {
	if len(plans.Versions) == 0 {
		return nil
	}
	return &plans.Versions[len(plans.Versions)-1].Plan
}

func (r stepsIssueReader) read(key, rootTask string) ([]model.StepTask, error) {
	if r.path[key] {
		return nil, nil
	}
	r.path[key] = true
	defer delete(r.path, key)
	q := r.server.deps.Store.Pool
	plans, err := r.plansOf(key)
	if err != nil {
		return nil, err
	}
	steps, err := workflowstore.IssueSteps(r.ctx, q, key)
	if err != nil {
		return nil, err
	}
	tasks := issueStepTasks(key, plans.Versions, steps).Tasks
	if rootTask != "" {
		parts := make(map[string][]string)
		for _, task := range tasks {
			if task.PartOf != "" {
				parts[task.PartOf] = append(parts[task.PartOf], task.Task)
			}
		}
		inSubtree := map[string]bool{rootTask: true}
		queue := []string{rootTask}
		for len(queue) > 0 {
			parent := queue[0]
			queue = queue[1:]
			for _, part := range parts[parent] {
				if !inSubtree[part] {
					inSubtree[part] = true
					queue = append(queue, part)
				}
			}
		}
		tasks = slices.DeleteFunc(tasks, func(task model.StepTask) bool { return !inSubtree[task.Task] })
	}
	plan := latestStepPlan(plans)
	if plan == nil || !slices.ContainsFunc(plan.Tasks, func(task workflowstore.PlanTask) bool { return task.Owner != "" || task.Issue != "" }) {
		return tasks, nil
	}
	bindings, err := workflowstore.BindingsFrom(r.ctx, q, key)
	if err != nil {
		return nil, err
	}
	byTask := map[string]workflowstore.Binding{}
	for _, b := range bindings {
		if b.PublishedTask(plan) != nil {
			b.Generation = plan.Generation
			byTask[b.Task] = b
		}
	}
	for i := range tasks {
		t := &tasks[i]
		b, found := byTask[t.Task]
		if !found {
			continue
		}
		t.WorkReady, t.VerificationPending, err = r.server.subWorkflowProgress(r.ctx, b)
		if err != nil {
			return nil, err
		}
		if b.View {
			t.View = b.Child
			continue
		}
		t.Issue = b.Child
		t.Children, err = r.read(b.Child, "")
		if err != nil {
			return nil, err
		}
	}
	return tasks, nil
}

func (s *server) subWorkflowProgress(ctx context.Context, b workflowstore.Binding) (ready, pending *bool, err error) {
	state, open, err := s.readSubWorkflowState(ctx, b)
	if err != nil || state.BlockID == "" {
		return nil, nil, err
	}
	verificationPending := false
	if state.WorkReady && open {
		checks, _, _, err := s.readIssueChecks(ctx, b.Child, "", nil, nil, nil)
		if err != nil {
			return nil, nil, err
		}
		verificationPending = slices.ContainsFunc(checks.Checks, func(check displaymodel.CheckBlock) bool {
			return check.PassStands.Answer != model.PassStandsYes
		})
	}
	return &state.WorkReady, &verificationPending, nil
}

func (s *server) readSubWorkflowState(ctx context.Context, b workflowstore.Binding) (legion.SubWorkflowState, bool, error) {
	var data []byte
	var open bool
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select c.value, i.closed_at is null
		from issues i
		left join legion_current c on c.project = i.project_key and c.issue_key = $2 and c.field = $3
		join legion_settings ls on ls.project = i.project_key
		where i.key = $1
	`, b.Child, b.Parent, legion.FieldSubWorkflows).Scan(&data, &open)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && len(data) == 0 {
		return legion.SubWorkflowState{}, false, nil
	}
	if err != nil {
		return legion.SubWorkflowState{}, false, err
	}
	var states map[string]legion.SubWorkflowState
	if err := json.Unmarshal(data, &states); err != nil {
		return legion.SubWorkflowState{}, false, err
	}
	state, exists := states[b.Task]
	if !exists || state.Generation != b.Generation || state.BlockID != b.BlockID {
		return legion.SubWorkflowState{}, false, nil
	}
	return state, open, nil
}

// verifiedSubWorkflowInclusion reads the canonical binding's state, not the parent's latest
// merge or an attributed pull request of the child. A removed or replaced binding cannot use
// a snapshot left by its earlier plan.
func (s *server) verifiedSubWorkflowInclusion(ctx context.Context, child string) (*legion.SubWorkflowInclusion, error) {
	pool := s.deps.Store.Pool
	bindings, err := workflowstore.BindingsOf(ctx, pool, child)
	if err != nil {
		return nil, err
	}
	for _, b := range bindings {
		if b.View {
			continue
		}
		plans, err := workflowstore.IssuesPlans(ctx, pool, []string{b.Parent})
		if err != nil {
			return nil, err
		}
		if b.PublishedTask(latestStepPlan(plans[b.Parent])) == nil {
			continue
		}
		state, _, err := s.readSubWorkflowState(ctx, b)
		if err != nil {
			return nil, err
		}
		if inclusion := state.Inclusion; inclusion != nil && inclusion.Child == child &&
			inclusion.Number > 0 && inclusion.Base != "" && inclusion.MergeCommit != "" {
			return inclusion, nil
		}
	}
	return nil, nil
}
