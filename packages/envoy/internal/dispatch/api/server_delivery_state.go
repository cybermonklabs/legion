package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

type serverDeliveryState struct {
	sweepBatch            int
	deliveryHub           *deliveryHub
	deliveryAcceptLatency *metrics.Histogram
	eventRelay            *eventStreamRelay
	detached              duty.Work
	beforeTreeStore       func()
}
