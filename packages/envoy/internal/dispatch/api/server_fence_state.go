package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/metrics"
)

type serverFenceState struct {
	legionFenceChecks, legionFenceRaises            *metrics.Counter
	fenceMounted                                    func(name string)
	afterFenceCheck, afterFenceGate, afterRaiseGate func()
	afterCloseSettlement                            func(ctx context.Context, key string)
}
