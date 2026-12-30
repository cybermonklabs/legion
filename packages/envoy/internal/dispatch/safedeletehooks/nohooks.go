//go:build !testhooks

package safedeletehooks

import (
	"context"
	"time"
)

// Switches holds no switch in the production build: every check is on, and nothing is slowed,
// paused or failed.
type Switches struct{}

func (*Switches) CapabilityCheckOn() bool { return true }

func (*Switches) DeleteCountFenceOn() bool { return true }

func (*Switches) CountCheckOpenFlagOnly() bool { return false }

func (*Switches) GenerationCheckOn() bool { return true }

func (*Switches) FailNextAppend(string) bool { return false }

func (*Switches) StoreDelay() time.Duration { return 0 }

func (*Switches) ObserverDelay() time.Duration { return 0 }

func (*Switches) HoldOn(string) bool { return true }

func (*Switches) EarlierPageClosedWith4410() bool { return false }

func (*Switches) AwaitSettlementCommit(context.Context, string) {}

func (*Switches) AwaitParkedAppend(context.Context, string) {}
