package webhook

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/webhookseries"
)

// The webhook routes' series of their own, as docs/architecture.md's "Delivery and traffic series"
// names them; their deliveries and body sizes count in webhookseries.
const (
	refusedMetric        = "envoy_webhook_refused_total"
	ciObservationsMetric = "envoy_ci_observations_total"
)

// The `result` values of envoy_webhook_deliveries_total: what the handler did with a delivery whose
// signature verified.
const (
	// resultPublished is a delivery whose envelopes the handler published.
	resultPublished = "published"
	// resultCIRecorded is a delivery the CI branch recorded, which publishes nothing.
	resultCIRecorded = "ci_recorded"
	// resultIgnored is a delivery the handler published nowhere and recorded nothing of.
	resultIgnored = "ignored"
	// resultRefused is a delivery refused after its signature verified: a body that is no JSON or a
	// GitHub envelope that fails validation (400), or an envelope or a CI observation the bus
	// refuses (422, bus.ErrRefused).
	resultRefused = "refused"
	// resultFailed is a delivery whose CI record or envelope publish failed, answered 503 so its
	// sender delivers it again; each redelivery counts again.
	resultFailed = "failed"
)

// The `reason` values of envoy_webhook_refused_total: why a route refused a delivery before its
// signature verified.
const (
	// reasonMissingHeaders is a GitHub delivery with no X-GitHub-Delivery or no X-GitHub-Event.
	reasonMissingHeaders = "missing_headers"
	// reasonInvalidSignature is a delivery whose signature does not check.
	reasonInvalidSignature = "invalid_signature"
)

// Series is the series the webhook routes count in. A handler given none (WithSeries) counts
// nothing.
type Series struct {
	deliveries     *webhookseries.Deliveries
	refused        *metrics.WholeCounter
	ciObservations *metrics.FixedCounter
}

// NewSeries registers the webhook routes' series on met: envoy_webhook_deliveries_total with the
// handler's results and envoy_webhook_body_bytes (webhookseries.NewDeliveries);
// envoy_webhook_refused_total, by route, kept whole, and reason; and envoy_ci_observations_total
// by what the CI record decided (cistore.Decision).
func NewSeries(met *metrics.Registry) *Series {
	return &Series{
		deliveries: webhookseries.NewDeliveries(met, resultPublished, resultCIRecorded, resultIgnored, resultRefused, resultFailed),
		refused: met.NewWholeCounter(refusedMetric,
			"Webhook deliveries a route refused at its header or signature check, by route and reason, with no event and no hook",
			metrics.WholeLabels{
				Whole: []string{"route"},
				Fixed: []metrics.Label{{Name: "reason", Values: []string{reasonMissingHeaders, reasonInvalidSignature}}},
			}),
		ciObservations: met.NewFixedCounter(ciObservationsMetric,
			"Check observations of webhook deliveries the CI record folded, by what the record decided",
			metrics.Label{Name: "outcome", Values: []string{string(cistore.DecisionNew), string(cistore.DecisionTransition), string(cistore.DecisionRepeat)}}),
	}
}

// failedResult is the result of a delivery whose CI record or publish failed with err, as
// failureOutcome answers it: refused for a refusal it answers 422, and failed for a failure it
// answers 503, which its sender delivers again, a publish still in process from an earlier
// delivery included.
func failedResult(err error) string {
	if _, status, _ := failureOutcome(err); status == http.StatusServiceUnavailable {
		return resultFailed
	}
	return resultRefused
}

func (s *Series) delivery(route, event, action, hook, result string, size int) {
	if s == nil {
		return
	}
	s.deliveries.Count(route, event, action, hook, result, size)
}

// refusal counts one delivery route refused before its signature verified, for reason.
func (s *Series) refusal(route, reason string) {
	if s == nil {
		return
	}
	s.refused.Inc(route, reason)
}

// ciObservation counts one check observation the CI record folded, by what it decided.
func (s *Series) ciObservation(decision cistore.Decision) {
	if s == nil {
		return
	}
	s.ciObservations.Inc(string(decision))
}
