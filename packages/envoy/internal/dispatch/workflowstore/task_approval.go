package workflowstore

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// RequiresSourceApproval reports whether the task's start rests on the issue's design approval.
func (task PlanTask) RequiresSourceApproval() bool {
	return task.ProducesWork()
}

// TaskDesignReadinessChanged advances the current slots that depend on a change to the issue's design gate: the
// tasks whose start rests on that approval, and the generated merger, retro and production checks of those that
// merge separately. It answers the id of each slot whose readiness it moved (TaskReadinessMoved), or none where
// the issue has no task-form plan.
func TaskDesignReadinessChanged(ctx context.Context, tx pgx.Tx, issue string) ([]string, error) {
	selected, err := NewestPlan(ctx, tx, issue)
	if err != nil || !selected.TaskForm() {
		return nil, err
	}
	plan := *selected
	plan.Tasks = nil
	var gated []string
	for _, task := range selected.Tasks {
		if task.RequiresSourceApproval() {
			plan.Tasks = append(plan.Tasks, task)
			gated = append(gated, task.ID)
		}
	}
	return TaskReadinessMoved(ctx, tx, &plan, gated)
}
