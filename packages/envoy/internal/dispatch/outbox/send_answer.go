package outbox

import (
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

var (
	errPastHoldDeadline = bus.ErrWindowDeadline
	// errSendRefused is not envoybus.ErrRefused, which is a missing right: that send is tried again.
	errSendRefused = bus.ErrRefused
)

// RoundTripMetric is the histogram of the time from a send of the outbox to its acknowledgement, by
// the destination's kind.
const RoundTripMetric = "envoy_dispatch_outbox_publish_round_trip_seconds"

// RoundTrips is RoundTripMetric's series (Deps.RoundTrips). A nil one observes nothing.
type RoundTrips struct {
	histogram *metrics.FixedHistogram
}

// NewRoundTrips registers RoundTripMetric on registry with buckets.
func NewRoundTrips(registry *metrics.Registry, buckets []float64) *RoundTrips {
	return &RoundTrips{histogram: registry.NewFixedHistogram(RoundTripMetric,
		"Seconds from each acknowledged send's hand-off to its answer, by the destination's kind: the stream answers owner_topic, session, task_dependency, role_forward and role_kept by storing the message, and the delivery's own transport answers delivery_intent. A fast batch's first message and its commit each count as one send.",
		buckets, metrics.Label{Name: "destination", Values: destinationKinds})}
}

// Observe records send under its destination's kind.
func (r *RoundTrips) Observe(send bus.AcknowledgedSend) {
	r.observe(plainSendKind(send.Subject), send.RoundTrip)
}

func (r *RoundTrips) observe(kind string, roundTrip time.Duration) {
	if r == nil {
		return
	}
	r.histogram.Observe(roundTrip.Seconds(), kind)
}
