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
