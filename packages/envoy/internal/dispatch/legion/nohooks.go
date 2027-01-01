//go:build !testhooks

package legion

type intakeHooks struct{}

func (intakeHooks) runAfterTakeOver(body func()) { body() }

func (intakeHooks) afterCallQueued(string) {}

func (intakeHooks) afterWakeHandled() {}

// StepHooks is what a build with test hooks runs inside TransactionStep.
type StepHooks struct{}

func (StepHooks) afterGate() {}

// RaiseHooks is what a build with test hooks runs inside RaiseFence.
type RaiseHooks struct{}

func (RaiseHooks) beforeLocks() {}

func (RaiseHooks) afterGate() {}

func (RaiseHooks) afterSetupFailed(error) {}
