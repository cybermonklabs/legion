package duty

import (
	"context"
	"log/slog"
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

func ExclusiveOn(ctx context.Context, c clock.Clock, logger *slog.Logger, leases Leases, name string, due time.Time, period time.Duration, pass func(context.Context)) bool {
	return exclusiveOn(ctx, c, logger, leases, name, due, period, false, pass)
}

func RunLeasedUnderGate(ctx context.Context, name string, interval time.Duration, first FirstTick, exclusive ExclusiveFunc, pass func(context.Context)) {
	runLeased(ctx, clock.Real(), nil, nil, name, interval, first, exclusive, pass)
}

func (l WokenLoop) Run(ctx context.Context, exclusive ExclusiveFunc) { l.run(ctx, exclusive) }

func (f Fence) WithIdleBound(idle time.Duration) Fence {
	f.idle = idle
	return f
}
