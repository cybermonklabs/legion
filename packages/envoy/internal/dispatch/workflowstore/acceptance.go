package workflowstore

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var AcceptanceNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("dispatch-acceptance"))

func AcceptanceStepID(issue, repo string, pullRequest int, head string) string {
	return uuid.NewSHA1(AcceptanceNamespace, fmt.Appendf(nil, "%s/%s/%d/%s", issue, repo, pullRequest, head)).String()
}

func AcceptanceSteps(ctx context.Context, q store.Queryer, issue string) ([]StepRead, error) {
	plan, err := NewestPlan(ctx, q, issue)
	if err != nil || plan == nil {
		return nil, err
	}
	type place struct {
		task string
		step int
	}
	var acceptance []StepRead
	positions := map[place]int{}
	for _, task := range plan.Tasks {
		for index, name := range task.Steps {
			if name == "acceptance:owner" {
				positions[place{task.ID, index + 1}] = len(acceptance)
				acceptance = append(acceptance, StepRead{Step: Step{Task: task.ID, Place: index + 1,
					Generation: plan.Generation, Kind: StepKindStep, Role: RoleAcceptance}})
			}
		}
	}
	if len(acceptance) == 0 {
		return nil, nil
	}
	steps, err := IssueSteps(ctx, q, issue)
	if err != nil {
		return nil, err
	}
	for i := range steps {
		step := &steps[i]
		if step.Generation != plan.Generation || step.Kind != StepKindStep || step.Role != RoleAcceptance || !step.madeByDaemonSession() {
			continue
		}
		if index, held := positions[place{step.Task, step.Place}]; held {
			acceptance[index] = *step
		}
	}
	return acceptance, nil
}
