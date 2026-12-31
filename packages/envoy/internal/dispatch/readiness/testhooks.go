//go:build testhooks

package readiness

// DecisionsStepHold keeps the decisions step from running where HoldDecisionsStep is set
// (cmd/dispatch: DISPATCH_TEST_HOLD_DECISIONS_STEP).
type DecisionsStepHold struct{ HoldDecisionsStep bool }

// DecisionsStepHeld is whether the decisions step is held.
func (h DecisionsStepHold) DecisionsStepHeld() bool { return h.HoldDecisionsStep }
