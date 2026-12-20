package workflowstore

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AcceptanceSteps answers each acceptance:owner step of the issue's newest plan, in plan order,
// with its newest run in that plan's generation, matched by task, place, kind and role as the
// steps route does. A step that has not run has its planned identity and no result or commit.
// No plan, or a plan without that step, answers none. Default and owner plans are read alike.
// EndCommit is the accepted head only when Result is passed; an absent commit proves no head.
// Only a run the Legion daemon made (Step.MadeByDaemon) is a run of the plan's step: a run a person
// made, an assignee's acceptance (PutOwnAcceptance), whatever its start, place or result, is never
// answered here, so it can never satisfy the merge bot's gate on a Legion issue.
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
		if step.Generation != plan.Generation || step.Kind != StepKindStep || step.Role != RoleAcceptance || !step.MadeByDaemon() {
			continue
		}
		if index, held := positions[place{step.Task, step.Place}]; held {
			acceptance[index] = *step
		}
	}
	return acceptance, nil
}
