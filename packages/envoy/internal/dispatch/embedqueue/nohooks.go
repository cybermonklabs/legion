//go:build !testhooks

package embedqueue

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"

type depsHooks struct{}

func (depsHooks) runBeforeCoverageWait(error, <-chan struct{}) {}

func (depsHooks) wokenHooks() duty.WokenHooks { return duty.WokenHooks{} }

type countsHooks struct{}

func (countsHooks) runAfterRecountInputsLocked() {}
