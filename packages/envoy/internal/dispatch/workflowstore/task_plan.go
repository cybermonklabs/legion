package workflowstore

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

func taskPlan(tasks []PlanTask) bool {
	return slices.ContainsFunc(tasks, func(task PlanTask) bool {
		return task.Role != "" || task.Type != "" || task.Agent != "" || task.Model != "" ||
			task.Attests != nil || task.Workspace != nil || task.Merges != nil || task.Repository != "" || task.PullRequest != 0
	})
}

func (p *Plan) TaskForm() bool {
	return p != nil && taskPlan(p.Tasks)
}

func (task PlanTask) TaskKey() string {
	if task.BlockID != "" {
		return task.BlockID
	}
	return "default/" + task.ID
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
		if !taskForm.MatchString(task.ID) || byID[task.ID].ID != "" || keys[task.TaskKey()] {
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
		for _, refs := range [][]string{taskNeeds(task), task.Attests} {
			seen := make(map[string]bool, len(refs))
			for _, name := range refs {
				other, ok := byID[name]
				if !ok || seen[name] {
					return refusal(ErrPlanInput, "task %s names a missing or duplicate input %q", task.ID, name)
				}
				seen[name] = true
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
	return nil
}

// SeparatelyMerges answers whether the plan's task merges its own work separately: the task's own
// mark where it carries one, else a producer of work that no other producer of the plan needs.
// It is the one rule of which tasks merge; SyncTaskPlan stamps each slot with it, and the task
// reads and issue_unmet_blockers read the stamp rather than deciding it again.
func (p *Plan) SeparatelyMerges(task PlanTask) bool {
	if task.Merges != nil {
		return *task.Merges
	}
	if !task.ProducesWork() {
		return false
	}
	return !slices.ContainsFunc(p.Tasks, func(other PlanTask) bool {
		return other.ProducesWork() && slices.Contains(taskNeeds(other), task.ID)
	})
}

func SyncTaskPlan(ctx context.Context, tx pgx.Tx, issue string, previous, selected *Plan) error {
	if !selected.TaskForm() {
		return nil
	}
	keys := make([]string, 0, len(selected.Tasks))
	slugs := make([]string, 0, len(selected.Tasks))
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
		keys, slugs = append(keys, key), append(slugs, task.ID)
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
	_, err := tx.Exec(ctx, `
		insert into workflow_task_slots (issue_key, task_key, task_id, merges)
		select $1, t.key, t.slug, t.merges from unnest($2::text[], $3::text[], $4::boolean[]) t(key, slug, merges)
		on conflict (issue_key, task_key) do update set task_id = excluded.task_id, merges = excluded.merges
		where workflow_task_slots.task_id <> excluded.task_id or workflow_task_slots.merges <> excluded.merges
	`, issue, keys, slugs, merges)
	if err != nil {
		return err
	}
	if len(old) > 0 {
		_, err = tx.Exec(ctx, `
			update workflow_task_slots set cancelled = true, readiness_revision = readiness_revision + 1
			where issue_key = $1 and not cancelled and not (task_key = any($2::text[]))
		`, issue, keys)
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
	for again := true; again; {
		again = false
		for _, task := range plan.Tasks {
			if !affected[task.ID] && (slices.ContainsFunc(taskNeeds(task), func(in string) bool { return affected[in] }) ||
				slices.ContainsFunc(task.Attests, func(in string) bool { return affected[in] })) {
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
	_, err := tx.Exec(ctx, `update workflow_task_slots set readiness_revision = readiness_revision + 1
		where issue_key = $1 and task_key = any($2::text[])`, plan.Issue, keys)
	return err
}
