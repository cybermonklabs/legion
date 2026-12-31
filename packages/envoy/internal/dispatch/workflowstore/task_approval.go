package workflowstore

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// RequiresSourceApproval reports whether the task's start rests on the issue's design approval.
func (task PlanTask) RequiresSourceApproval() bool {
	return task.ProducesWork()
}

// TaskDesignReadinessChanged advances the current slots that depend on a change to the issue's design gate. It
// answers the tasks whose start rests on that approval, whose readiness it moved, or none where the issue has no
// task-form plan.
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
	if err := TaskReadinessChanged(ctx, tx, &plan, gated); err != nil {
		return nil, err
	}
	return gated, nil
}
