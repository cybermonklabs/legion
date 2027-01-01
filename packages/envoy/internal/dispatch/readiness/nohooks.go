//go:build !testhooks

package readiness

// DecisionsStepHold is empty: the production build always runs the decisions step.
type DecisionsStepHold struct{}

// DecisionsStepHeld is whether the decisions step is held.
func (DecisionsStepHold) DecisionsStepHeld() bool { return false }
