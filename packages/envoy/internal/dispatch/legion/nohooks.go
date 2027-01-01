//go:build !testhooks

package legion

import "time"

type intakeHooks struct{}

func (intakeHooks) runAfterTakeOver(body func()) { body() }

func (intakeHooks) afterCallQueued(string) {}

func (intakeHooks) afterWakeHandled() {}

func (intakeHooks) discoveryTime(now time.Time) time.Time { return now }

// StepHooks is what a build with test hooks runs inside TransactionStep.
type StepHooks struct{}

func (StepHooks) afterGate() {}

// RaiseHooks is what a build with test hooks runs inside RaiseFence.
type RaiseHooks struct{}

func (RaiseHooks) beforeLocks() {}

func (RaiseHooks) afterGate() {}

func (RaiseHooks) afterSetupFailed(error) {}
