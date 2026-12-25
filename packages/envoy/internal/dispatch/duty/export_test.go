package duty

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const (
	TakeLease        = takeLease
	FreeLease        = freeLease
	LeaseCallTimeout = leaseCallTimeout
	TakeHold         = takeHold
	RenewHold        = renewHold
	SetHoldToken     = setHoldToken
	ReadPeriod       = readPeriod
)

var ErrLockNotHeld = errLockNotHeld

var PeriodBoundary = periodBoundary

var JitterN = &jitterN

var ExclusiveOn = exclusiveOn

func RunLeasedUnderGate(ctx context.Context, name string, interval time.Duration, first FirstTick, exclusive ExclusiveFunc, pass func(context.Context)) {
	runLeased(ctx, clock.Real(), nil, nil, name, interval, first, exclusive, pass)
}

func (l WokenLoop) Run(ctx context.Context, exclusive ExclusiveFunc) { l.run(ctx, exclusive) }

func (f Fence) WithIdleBound(idle time.Duration) Fence {
	f.idle = idle
	return f
}
