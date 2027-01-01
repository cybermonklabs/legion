package waya

import (
	"context"
	"fmt"
)

// ArmOf carries out the steps of some actions of a model with the state S on real code and compares what the code then holds with the model.
type ArmOf[S any] interface {
	Name() string
	Actions() []string
	Carry(ctx context.Context, step StepOf[S]) error
}

// Arm is an arm of module wayA.
type Arm = ArmOf[State]

// Replay gives each step of the trace, in order, to the arm that names its action.
// It carries out nothing when two arms name one action, or when no arm names the action of a step.
func Replay[S any](ctx context.Context, trace TraceOf[S], arms ...ArmOf[S]) error {
	carriers := make(map[string]ArmOf[S])
	for _, arm := range arms {
		for _, action := range arm.Actions() {
			if other, taken := carriers[action]; taken {
				return fmt.Errorf("the arms %s and %s both carry out %s", other.Name(), arm.Name(), action)
			}
			carriers[action] = arm
		}
	}
	for _, step := range trace.Steps {
		if carriers[step.Action] == nil {
			return fmt.Errorf("step %d: no arm carries out %s", step.Index, step.Action)
		}
	}
	for _, step := range trace.Steps {
		arm := carriers[step.Action]
		if err := arm.Carry(ctx, step); err != nil {
			return fmt.Errorf("step %d (%s), arm %s: %w", step.Index, step.Action, arm.Name(), err)
		}
	}
	return nil
}
