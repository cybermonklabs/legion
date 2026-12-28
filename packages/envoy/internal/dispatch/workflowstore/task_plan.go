package workflowstore

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// IsTaskPlan reports whether any definition uses a task-form field.
// It also recognizes invalid task-form input so the caller can enforce task authority before validation.
func IsTaskPlan(tasks []PlanTask) bool {
	return slices.ContainsFunc(tasks, func(task PlanTask) bool {
		return task.Role != "" || task.Type != "" || task.Agent != "" || task.Model != "" ||
			task.Attests != nil || task.Workspace != nil || task.Merges != nil || task.Repository != "" || task.PullRequest != 0
	})
}

// TaskForm reports whether the plan defines tasks with attempts instead of positional steps.
func (p *Plan) TaskForm() bool {
	return p != nil && IsTaskPlan(p.Tasks)
}

// HasTaskSlots reports whether the issue has ever selected a task-form workflow.
func HasTaskSlots(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	var found bool
	err := q.QueryRow(ctx, `select exists (select 1 from workflow_task_slots where issue_key = $1)`, issue).Scan(&found)
	return found, err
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

// SyncTaskPlan updates task slots for a selected plan while the caller holds the issue lock.
// It preserves attempts, reports and archives, and refuses to reopen custody that has not ended.
func SyncTaskPlan(ctx context.Context, tx pgx.Tx, issue string, previous, selected *Plan, reasons map[string]string) error {
	if !selected.TaskForm() {
		return nil
	}
	keys := make([]string, len(selected.Tasks))
	slugs := make([]string, len(selected.Tasks))
	defects := make([]string, len(selected.Tasks))
	for i, task := range selected.Tasks {
		keys[i], slugs[i], defects[i] = task.TaskKey(), task.ID, task.FixesDefect
	}
	reopened, err := reopenCancelledTasks(ctx, tx, issue, keys)
	if err != nil {
		return err
	}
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
	for i, task := range selected.Tasks {
		key := keys[i]
		body, err := json.Marshal(task)
		if err != nil {
			return err
		}
		if reopened[key] || old[key] != string(body) {
			changed = append(changed, task.ID)
		}
		delete(old, key)
	}
	_, err = tx.Exec(ctx, `
		insert into workflow_task_slots as slot (issue_key, task_key, task_id, fixes_defect)
		select $1, t.key, t.slug, nullif(t.defect, '')::uuid from unnest($2::text[], $3::text[], $4::text[]) t(key, slug, defect)
		on conflict (issue_key, task_key) do update
		set task_id = excluded.task_id, fixes_defect = excluded.fixes_defect, cancelled = false, cancel_reason = null,
		    attempt = case when slot.cancelled then null else slot.attempt end,
		    closed_at = case when slot.cancelled then null else slot.closed_at end,
		    release_id = case when slot.cancelled then null else slot.release_id end
		where slot.cancelled or slot.task_id <> excluded.task_id or slot.fixes_defect is distinct from excluded.fixes_defect
			or slot.cancel_reason is not null
	`, issue, keys, slugs, defects)
	if err != nil {
		return err
	}
	if len(old) > 0 {
		given, err := json.Marshal(reasons)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			update workflow_task_slots set cancelled = true, readiness_revision = readiness_revision + 1,
				cancel_reason = $3::jsonb->>task_id
			where issue_key = $1 and not cancelled and not (task_key = any($2::text[]))
		`, issue, keys, given)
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

// A plan edit is not proof that a worker has stopped. An exact launch end (or
// completed release) must precede new custody. Retire ended launches so any later
// report from the original binding is kept as history, not a current result.
func reopenCancelledTasks(ctx context.Context, tx pgx.Tx, issue string, keys []string) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `select task_key from workflow_task_slots
		where issue_key = $1 and cancelled and task_key = any($2::text[])`, issue, keys)
	if err != nil {
		return nil, err
	}
	cancelled, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(cancelled) == 0 {
		return nil, err
	}
	reopening := make(map[string]bool, len(cancelled))
	for _, key := range cancelled {
		reopening[key] = true
	}
	workflow, err := ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	for _, attempt := range workflow.Attempts {
		if !reopening[attempt.TaskKey] {
			continue
		}
		for _, launch := range attempt.Launches {
			if !launch.Retired && launch.EndedAt == nil {
				return nil, refusal(ErrPlanInput, "task %s cannot be re-added before launch %d of attempt %s ends", attempt.TaskKey, launch.Number, attempt.ID)
			}
		}
	}
	for _, round := range workflow.FailureRounds {
		for _, id := range round.Members {
			a := workflow.Attempt(id)
			// Keep the old owed attempt out of the round. It is skipped as long
			// as its slot is cancelled, so the other members can settle it.
			if a != nil && reopening[a.TaskKey] && !slices.Contains(round.Released, id) &&
				(a.Report == nil || a.Decision == "waiting") {
				return nil, refusal(ErrPlanInput, "task %s cannot be re-added before failure round %s settles", a.TaskKey, round.ID)
			}
		}
	}
	_, err = tx.Exec(ctx, `update workflow_run_launches l set retired = true
		from workflow_task_attempts a
		where a.issue_key = $1 and a.task_key = any($2::text[]) and l.issue_key = a.issue_key and l.run_id = a.id and not l.retired`,
		issue, cancelled)
	return reopening, err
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
