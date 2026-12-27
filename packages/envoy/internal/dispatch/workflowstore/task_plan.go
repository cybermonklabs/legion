package workflowstore

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func taskPlan(tasks []PlanTask) bool {
	if len(tasks) == 0 {
		return tasks != nil
	}
	return slices.ContainsFunc(tasks, func(task PlanTask) bool {
		return task.Role != "" || task.Type != "" || task.Agent != "" || task.Model != "" ||
			task.Attests != nil || task.Workspace != nil || task.Merges != nil || task.Repository != "" || task.PullRequest != 0 ||
			task.ChildIssue != "" || len(task.QualifiedNeeds) != 0
	})
}

func (p *Plan) TaskForm() bool {
	return p != nil && taskPlan(p.Tasks)
}

func (task PlanTask) TaskKey() string {
	if task.slotKey != "" {
		return task.slotKey
	}
	if task.BlockID != "" {
		return task.BlockID
	}
	return "default/" + task.ID
}

// CarryTaskSlotKeys preserves the slot of an authored block and the equivalent default
// work an architect is putting into the same issue run's plan.
func (p *Plan) CarryTaskSlotKeys(planID string, source *string, generation *int64, tasks []PlanTask) {
	for i := range tasks {
		tasks[i].slotKey = ""
	}
	if !p.TaskForm() || source == nil {
		return
	}
	continuesDefault := *source == PlanSourceOwner && p.Source == PlanSourceDefault && generation != nil &&
		planID == p.ID && *generation == p.Generation
	for i := range tasks {
		task := &tasks[i]
		prior := p.taskByID(task.ID)
		if prior == nil {
			continue
		}
		if *source != PlanSourceOwner || task.BlockID == "" {
			if *source == PlanSourceDefault && p.Source == PlanSourceDefault && prior.BlockID == task.BlockID && prior.slotKey != "" {
				task.slotKey = prior.slotKey
			}
			continue
		}
		if prior.BlockID == task.BlockID {
			task.slotKey = prior.slotKey
			continue
		}
		if continuesDefault && prior.BlockID == "" &&
			reflect.DeepEqual(taskExecutionDefinition(*prior), taskExecutionDefinition(*task)) {
			task.slotKey = prior.TaskKey()
		}
	}
}

// PlanTaskTransfer moves a selected task to a new binding in the same issue.
type PlanTaskTransfer struct {
	Task    string `json:"task" required:"true"`
	Binding string `json:"binding" required:"true"`
}

// TransferTaskSlotKeys attaches new bindings to the original slots.
func (p *Plan) TransferTaskSlotKeys(tasks []PlanTask, transfers []PlanTaskTransfer) error {
	if len(transfers) == 0 {
		return nil
	}
	if !p.TaskForm() {
		return refusal(ErrPlanInput, "transfers require an existing task plan")
	}
	candidate := make(map[string]*PlanTask, len(tasks))
	for i := range tasks {
		candidate[tasks[i].ID] = &tasks[i]
	}
	bindings := make(map[string]string, len(transfers))
	assigned := make(map[string]bool, len(transfers))
	for _, transfer := range transfers {
		switch {
		case p.taskByID(transfer.Task) == nil || candidate[transfer.Task] != nil:
			return refusal(ErrPlanInput, "task transfer must name a removed task, got %q", transfer.Task)
		case p.taskByID(transfer.Binding) != nil || candidate[transfer.Binding] == nil:
			return refusal(ErrPlanInput, "task transfer for %s must name a new binding, got %q", transfer.Task, transfer.Binding)
		case bindings[transfer.Task] != "" || assigned[transfer.Binding]:
			return refusal(ErrPlanInput, "task transfer for %s or binding %s appears more than once", transfer.Task, transfer.Binding)
		}
		bindings[transfer.Task] = transfer.Binding
		assigned[transfer.Binding] = true
	}
	for _, transfer := range transfers {
		prior := p.taskByID(transfer.Task)
		next := candidate[transfer.Binding]
		if !reflect.DeepEqual(transferExecutionDefinition(*prior, bindings), transferExecutionDefinition(*next, nil)) {
			return refusal(ErrPlanInput, "task transfer from %s to %s must keep the original execution definition", prior.ID, next.ID)
		}
	}
	for _, transfer := range transfers {
		candidate[transfer.Binding].slotKey = p.taskByID(transfer.Task).TaskKey()
	}
	return nil
}

func transferExecutionDefinition(task PlanTask, bindings map[string]string) PlanTask {
	rebind := func(names []string) []string {
		var out []string
		for _, name := range names {
			if binding := bindings[name]; binding != "" {
				name = binding
			}
			out = append(out, name)
		}
		return out
	}
	task = taskExecutionDefinition(task)
	task.ID = ""
	task.Needs = new(rebind(taskNeeds(task)))
	task.Attests = rebind(task.Attests)
	return task
}

func taskExecutionDefinition(task PlanTask) PlanTask {
	task.BlockID, task.slotKey, task.Text = "", "", ""
	task.Guidance, task.RolePrompt = model.PlanTaskGuidance{}, nil
	task.QualifiedNeeds, task.DependencyInputs = nil, nil
	return task
}

func (p *Plan) FixedGroup() bool {
	return p != nil && (p.Group == "default" || p.Group == "owner-alone")
}

// AllowsDefaultWorkText accepts only a body change on the saved generated work
// task. Selecting the first document may attach its blocks, but keeps the slots.
func (p *Plan) AllowsDefaultWorkText(tasks []PlanTask) bool {
	return slices.EqualFunc(p.Tasks, tasks, func(held, next PlanTask) bool {
		if held.TaskKey() != next.TaskKey() {
			return false
		}
		if p.Document == nil && held.BlockID == "" {
			next.BlockID = ""
		}
		held.slotKey, next.slotKey = "", ""
		if held.ID == "implementer" && held.Role == "implementer" {
			next.Text = held.Text
		}
		return reflect.DeepEqual(held, next)
	})
}

func taskNeeds(task PlanTask) []string {
	if task.Needs == nil {
		return nil
	}
	return *task.Needs
}

func validateTaskPlan(tasks []PlanTask) error {
	byID := make(map[string]PlanTask, len(tasks))
	keys := make(map[string]bool, len(tasks))
	pulls := make(map[StepPullRequest]bool)
	for _, task := range tasks {
		if !taskForm.MatchString(task.ID) || byID[task.ID].ID != "" || keys[task.TaskKey()] || task.TaskKey() == PlanningTaskKey {
			return refusal(ErrPlanInput, "task %q needs a valid, unique id and block identity", task.ID)
		}
		if !roleForm.MatchString(task.Role) || task.Steps != nil || task.Attesters != nil {
			return refusal(ErrPlanInput, "task %s needs one role and no positional steps or attesters", task.ID)
		}
		if task.Type != "" && !roleForm.MatchString(task.Type) ||
			task.Agent != "" && !contracts.StepAgentTextHolds(task.Agent) ||
			task.Model != "" && !contracts.StepAgentTextHolds(task.Model) {
			return refusal(ErrPlanInput, "task %s names an invalid role type, agent or model", task.ID)
		}
		if task.Workspace != nil && *task.Workspace != "issue" && *task.Workspace != "worktree" && *task.Workspace != "pod" {
			return refusal(ErrPlanInput, "task %s workspace must be issue, worktree or pod", task.ID)
		}
		if task.ChildIssue != "" && (task.PullRequest != 0 || task.Merges != nil && *task.Merges) {
			return refusal(ErrPlanInput, "task %s delegates to %s and cannot bind a pull request or a separate merge", task.ID, task.ChildIssue)
		}
		if task.PullRequest != 0 {
			pull := StepPullRequest{Repo: strings.ToLower(task.Repository), Number: task.PullRequest}
			if pull.Number < 1 || pull.Repo == "" || pulls[pull] {
				return refusal(ErrPlanInput, "task %s needs a positive pull request number, its repository, and no duplicate binding", task.ID)
			}
			pulls[pull] = true
		}
		byID[task.ID], keys[task.TaskKey()] = task, true
	}
	visiting := make(map[string]bool, len(tasks))
	visited := make(map[string]bool, len(tasks))
	var visit func(PlanTask) error
	visit = func(task PlanTask) error {
		if visiting[task.ID] {
			return refusal(ErrPlanInput, "task %s is in a cycle of dependencies", task.ID)
		}
		if visited[task.ID] {
			return nil
		}
		visiting[task.ID] = true
		for kind, refs := range [][]string{taskNeeds(task), task.Attests} {
			seen := make(map[string]bool, len(refs))
			for _, name := range refs {
				other, local := byID[name]
				qualified := kind == 0 && slices.ContainsFunc(task.QualifiedNeeds, func(need TaskNeed) bool {
					return need.Reference == name
				})
				if (!local && !qualified) || seen[name] {
					return refusal(ErrPlanInput, "task %s names a missing or duplicate input %q", task.ID, name)
				}
				seen[name] = true
				if !local {
					continue
				}
				if err := visit(other); err != nil {
					return err
				}
			}
		}
		delete(visiting, task.ID)
		visited[task.ID] = true
		return nil
	}
	for _, task := range tasks {
		if err := visit(task); err != nil {
			return err
		}
	}
	return validateTaskMergeWaits(tasks, byID)
}

type taskWait struct {
	id        string
	delivered bool
}

func (w *TaskWorkflow) needsTaskDelivery(task, input PlanTask) bool {
	return !task.Checking() && !task.Joins() && w.SeparatelyMerges(input)
}

func validateTaskMergeWaits(tasks []PlanTask, byID map[string]PlanTask) error {
	workflow := TaskWorkflow{Plan: &Plan{Tasks: tasks}}
	graph := make(map[taskWait][]taskWait, len(tasks))
	for _, task := range tasks {
		ready := taskWait{id: task.ID}
		for _, id := range taskNeeds(task) {
			graph[ready] = append(graph[ready], taskWait{id: id, delivered: workflow.needsTaskDelivery(task, byID[id])})
		}
		for _, id := range task.Attests {
			graph[ready] = append(graph[ready], taskWait{id: id})
		}
		if workflow.SeparatelyMerges(task) {
			delivered := taskWait{id: task.ID, delivered: true}
			_, checks := mergePlanTasks(workflow.Plan, task)
			graph[delivered] = append(graph[delivered], ready)
			for _, check := range checks {
				graph[delivered] = append(graph[delivered], taskWait{id: check.ID})
			}
		}
	}
	visited := make(map[taskWait]bool, len(graph))
	active := make(map[taskWait]int, len(graph))
	var path []taskWait
	var visit func(taskWait) error
	visit = func(wait taskWait) error {
		if start, cycling := active[wait]; cycling {
			names := make([]string, 0, len(path)-start+1)
			for _, step := range path[start:] {
				names = append(names, taskWaitName(step))
			}
			names = append(names, taskWaitName(wait))
			return refusal(ErrPlanInput, "cycle of task dependencies through merge delivery: %s", strings.Join(names, " needs "))
		}
		if visited[wait] {
			return nil
		}
		active[wait] = len(path)
		path = append(path, wait)
		for _, dependency := range graph[wait] {
			if err := visit(dependency); err != nil {
				return err
			}
		}
		path = path[:len(path)-1]
		delete(active, wait)
		visited[wait] = true
		return nil
	}
	for _, task := range tasks {
		if err := visit(taskWait{id: task.ID}); err != nil {
			return err
		}
	}
	return nil
}

func taskWaitName(wait taskWait) string {
	if wait.delivered {
		return wait.id + " (delivered)"
	}
	return wait.id + " (ready)"
}

func SyncTaskPlan(ctx context.Context, tx pgx.Tx, issue string, previous, selected *Plan, reasons map[string]string) error {
	if !selected.TaskForm() {
		return nil
	}
	keys := make([]string, 0, len(selected.Tasks))
	slugs := make([]string, 0, len(selected.Tasks))
	defects := make([]string, 0, len(selected.Tasks))
	merges := make([]bool, 0, len(selected.Tasks))
	changed := make([]string, 0, len(selected.Tasks))
	old := make(map[string]string)
	if previous.TaskForm() {
		for _, task := range previous.Tasks {
			body, err := json.Marshal(task)
			if err != nil {
				return err
			}
			old[task.TaskKey()] = string(body)
		}
	}
	for _, task := range selected.Tasks {
		key := task.TaskKey()
		keys, slugs, defects = append(keys, key), append(slugs, task.ID), append(defects, task.FixesDefect)
		merges = append(merges, selected.SeparatelyMerges(task))
		body, err := json.Marshal(task)
		if err != nil {
			return err
		}
		if old[key] != string(body) {
			changed = append(changed, task.ID)
		}
		delete(old, key)
	}
	for _, task := range selected.generatedTasks() {
		key := task.key()
		keys, slugs, defects = append(keys, key), append(slugs, key), append(defects, "")
		merges = append(merges, false)
	}
	_, err := tx.Exec(ctx, `
		insert into workflow_task_slots (issue_key, task_key, task_id, fixes_defect, merges)
		select $1, t.key, t.slug, nullif(t.defect, '')::uuid, t.merges
		from unnest($2::text[], $3::text[], $4::text[], $5::boolean[]) t(key, slug, defect, merges)
		on conflict (issue_key, task_key) do update set task_id = excluded.task_id, fixes_defect = excluded.fixes_defect,
			merges = excluded.merges, cancelled = false, cancel_reason = null
		where workflow_task_slots.task_id <> excluded.task_id or workflow_task_slots.fixes_defect is distinct from excluded.fixes_defect
			or workflow_task_slots.merges is distinct from excluded.merges or workflow_task_slots.cancelled or workflow_task_slots.cancel_reason is not null
	`, issue, keys, slugs, defects, merges)
	if err != nil {
		return err
	}
	if len(old) > 0 {
		removed := make([]string, 0, len(old))
		for key := range old {
			removed = append(removed, key)
		}
		given, err := json.Marshal(reasons)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			update workflow_task_slots set cancelled = true, readiness_revision = readiness_revision + 1,
				cancel_reason = $3::jsonb->>task_id
			where issue_key = $1 and not cancelled and task_key = any($2::text[])
		`, issue, removed, given)
		if err != nil {
			return err
		}
		workflow, err := ReadTaskWorkflow(ctx, tx, issue)
		if err != nil {
			return err
		}
		if err := workflow.FinishFailureRounds(ctx, tx); err != nil {
			return err
		}
	}
	return TaskReadinessChanged(ctx, tx, selected, changed)
}

func TaskReadinessChanged(ctx context.Context, tx pgx.Tx, plan *Plan, changed []string) error {
	if len(changed) == 0 || !plan.TaskForm() {
		return nil
	}
	affected := make(map[string]bool, len(changed))
	for _, task := range changed {
		affected[task] = true
	}
	taskID := make(map[string]string, len(plan.Tasks))
	for _, task := range plan.Tasks {
		taskID[task.TaskKey()] = task.ID
	}
	for again := true; again; {
		again = false
		for _, task := range plan.Tasks {
			if !affected[task.ID] && (slices.ContainsFunc(taskNeeds(task), func(in string) bool { return affected[in] }) ||
				slices.ContainsFunc(task.Attests, func(in string) bool { return affected[in] }) ||
				slices.ContainsFunc(task.QualifiedNeeds, func(need TaskNeed) bool {
					return need.Issue == plan.Issue && affected[taskID[need.TaskKey]]
				})) {
				affected[task.ID], again = true, true
			}
		}
	}
	keys := make([]string, 0, len(affected))
	for _, task := range plan.Tasks {
		if affected[task.ID] {
			keys = append(keys, task.TaskKey())
		}
	}
	for _, key := range changed {
		if _, generated := generatedTaskOf(key); generated {
			keys = append(keys, key)
		}
	}
	for _, source := range plan.Tasks {
		workflow := TaskWorkflow{Plan: plan}
		if !workflow.SeparatelyMerges(source) {
			continue
		}
		contributions, checks := mergePlanTasks(plan, source)
		touched := func(task PlanTask) bool { return affected[task.ID] }
		duty := generatedTask{generation: plan.Generation, serves: source.TaskKey()}
		if slices.ContainsFunc(contributions, touched) || slices.ContainsFunc(checks, touched) {
			duty.role = generatedMerger
			keys = append(keys, duty.key())
			duty.role = generatedRetro
			keys = append(keys, duty.key())
		}
		if affected[source.ID] {
			duty.role = generatedProduction
			keys = append(keys, duty.key())
		}
	}
	_, err := tx.Exec(ctx, `update workflow_task_slots set readiness_revision = readiness_revision + 1
		where issue_key = $1 and task_key = any($2::text[])`, plan.Issue, keys)
	return err
}
