package duty

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock"
)

const (
	LeaseNamespace   = leaseNamespace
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

func (h *Hold) TokenGuard() []uuid.UUID {
	h.tokenGate <- struct{}{}
	defer func() { <-h.tokenGate }()
	return append([]uuid.UUID{h.write}, h.unanswered...)
}
