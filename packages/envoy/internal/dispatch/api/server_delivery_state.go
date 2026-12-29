package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/metrics"
)

type serverDeliveryState struct {
	sweepBatch            int
	deliveryChanges       *delivery.ChangeMover
	unfetchable           unfetchableCounter
	deliveryHub           *deliveryHub
	deliveryAcceptLatency *metrics.Histogram
	eventRelay            *eventStreamRelay
	detached              duty.Work
	beforeTreeStore       func()
}

const deliveryAcceptSeconds = "envoy_dispatch_delivery_accept_seconds"

func registerDeliveryAcceptState(s *server, deps Deps) {
	if deps.Metrics == nil {
		return
	}
	s.deliveryAcceptLatency = deps.Metrics.NewHistogram(
		deliveryAcceptSeconds, "Seconds from a Dispatch delivery attempt's creation to acceptance.",
		[]float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60})
}
