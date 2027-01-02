//go:build !testhooks

package safedeletehooks

import (
	"context"

	"github.com/sjawhar/envoy/clock"
)

// Switches holds no switch in the production build: every check is on, and nothing is slowed,
// paused or failed.
type Switches struct{}

func (*Switches) CapabilityCheckOn() bool { return true }

func (*Switches) DeleteCountFenceOn() bool { return true }

func (*Switches) CountCheckOpenFlagOnly() bool { return false }

func (*Switches) GenerationCheckOn() bool { return true }

func (*Switches) BeforeAppend(string) error { return nil }

func (*Switches) AwaitStoreDelay(context.Context, clock.Clock) {}

func (*Switches) DelayObserver() {}

func (*Switches) AroundHold(_ string, hold func() <-chan struct{}) func() <-chan struct{} {
	return hold
}

func (*Switches) AwaitSettlementCommit(context.Context, string) {}

func (*Switches) AwaitParkedAppend(context.Context, string) {}
