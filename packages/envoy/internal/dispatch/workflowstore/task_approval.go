package workflowstore

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// RequiresSourceApproval reports whether the task's start rests on the issue's design approval.
func (task PlanTask) RequiresSourceApproval() bool {
	return task.ProducesWork()
}

// TaskDesignReadinessChanged advances the current slots that depend on a change to the issue's design gate.
func TaskDesignReadinessChanged(ctx context.Context, tx pgx.Tx, issue string) error {
	selected, err := NewestPlan(ctx, tx, issue)
	if err != nil || !selected.TaskForm() {
		return err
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
	return TaskReadinessChanged(ctx, tx, &plan, gated)
}
