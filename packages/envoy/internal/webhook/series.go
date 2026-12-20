package webhook

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The webhook routes' series, as docs/architecture.md's "Delivery and traffic series" names them.
const (
	deliveriesMetric     = "envoy_webhook_deliveries_total"
	refusedMetric        = "envoy_webhook_refused_total"
	bodyBytesMetric      = "envoy_webhook_body_bytes"
	ciObservationsMetric = "envoy_ci_observations_total"
)

// The `route` values: the route that took a delivery.
const (
	routeGitHub = "github"
	routeSlack  = "slack"
)

// labelNone is the `action` of a delivery that carries no action, and the `action` and `hook` of a
// Slack delivery.
const labelNone = "none"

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

// bodyBytesBuckets are the bounds of envoy_webhook_body_bytes, in bytes: from a Slack event's
// kilobyte to 16 MiB, every fourfold, under GitHub's 25 MB cap (githubMaxBody).
var bodyBytesBuckets = []float64{1 << 10, 4 << 10, 16 << 10, 64 << 10, 256 << 10, 1 << 20, 4 << 20, 16 << 20}

const webhookTupleLimit = 64

// Series is the series the webhook routes count in. A handler given none (WithSeries) counts
// nothing.
type Series struct {
	deliveries     *metrics.WholeCounter
	refused        *metrics.WholeCounter
	bodyBytes      *metrics.WholeHistogram
	ciObservations *metrics.FixedCounter
	labels         *metrics.LabelBound
}

// NewSeries registers the webhook routes' series on met: envoy_webhook_deliveries_total, whose
// route, event and hook are kept whole, event and hook within their bounds (delivery), and whose
// action and result take their values from lists (deliveryLists); envoy_webhook_refused_total, by
// route, kept whole, and reason; the body-size histogram envoy_webhook_body_bytes by route, with its
// maximum gauge on the real clock; and envoy_ci_observations_total by what the CI record decided
// (cistore.Decision).
func NewSeries(met *metrics.Registry) *Series {
	labels := met.LabelBound(webhookTupleLimit,
		metrics.BoundLabel{Name: "route", Fixed: true},
		metrics.BoundLabel{Name: "event", Form: eventValue},
		metrics.BoundLabel{Name: "hook", Form: hookID})
	// GitHub headers cannot consume the slots needed by Slack's signed, code-selected kinds.
	labels.Admit(deliveriesMetric, routeSlack, "message", labelNone)
	labels.Admit(deliveriesMetric, routeSlack, "mention", labelNone)
	return &Series{
		deliveries: met.NewWholeCounter(deliveriesMetric,
			"Webhook deliveries whose signature verified, counted once each before the CI branch returns, by route, event, action, hook and what the handler did with them",
			metrics.WholeLabels{
				Whole: []string{"route", "event", "hook"},
				Fixed: []metrics.Label{
					{Name: "action", Values: append(listedActions(), labelNone)},
					{Name: "result", Values: []string{resultPublished, resultCIRecorded, resultIgnored, resultRefused, resultFailed}},
				},
				Lists: deliveryLists,
			}),
		refused: met.NewWholeCounter(refusedMetric,
			"Webhook deliveries a route refused at its header or signature check, by route and reason, with no event and no hook",
			metrics.WholeLabels{
				Whole: []string{"route"},
				Fixed: []metrics.Label{{Name: "reason", Values: []string{reasonMissingHeaders, reasonInvalidSignature}}},
			}),
		bodyBytes: met.NewWholeHistogramWithMax(bodyBytesMetric,
			"The body size, in bytes, of each webhook delivery envoy_webhook_deliveries_total counts, by route",
			bodyBytesBuckets, nil, metrics.WholeLabels{Whole: []string{"route"}}),
		ciObservations: met.NewFixedCounter(ciObservationsMetric,
			"Check observations of webhook deliveries the CI record folded, by what the record decided",
			metrics.Label{Name: "outcome", Values: []string{string(cistore.DecisionNew), string(cistore.DecisionTransition), string(cistore.DecisionRepeat)}}),
		labels: labels,
	}
}

func eventValue(event string) bool {
	if len(event) > 64 {
		return false
	}
	for i := range len(event) {
		if event[i] != '_' && (event[i] < 'a' || event[i] > 'z') && (event[i] < '0' || event[i] > '9') {
			return false
		}
	}
	return event != ""
}

func hookID(hook string) bool {
	if hook == labelNone {
		return true
	}
	if len(hook) > 20 {
		return false
	}
	for i := range len(hook) {
		if hook[i] < '0' || hook[i] > '9' {
			return false
		}
	}
	return true
}

// deliveryLists is the action and result values a tuple of envoy_webhook_deliveries_total's whole
// values serves: a GitHub event's own actions from the action list and none, and none alone for a
// Slack delivery or an event outside the list, each with every result (and other, which every list
// gains). So a tuple serves only the actions its event can take, not every event's. No listed event
// is named other, so a tuple whose event counts as other serves none and other alone, and an
// action that its delivery's own event names counts as other there.
func deliveryLists(whole []string) [][]string {
	route, event := whole[0], whole[1]
	if route != routeGitHub {
		return [][]string{{labelNone}, nil}
	}
	return [][]string{append(slices.Clone(eventActions[event]), labelNone), nil}
}

// actionOf is the `action` of a verified GitHub delivery of event whose payload is payload: none
// for a payload with no action, as an event whose schema names none (push, status, ping) carries
// none; the action itself when the action list holds it for event; and other for any other, an
// event outside the list included.
func actionOf(event string, payload map[string]any) string {
	action, _ := payload["action"].(string)
	switch {
	case action == "":
		return labelNone
	case slices.Contains(eventActions[event], action):
		return action
	}
	return metrics.Other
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
	labels := s.labels.Admit(deliveriesMetric, route, event, hook)
	s.deliveries.Inc(labels[0], labels[1], labels[2], action, result)
	s.bodyBytes.Observe(float64(size), route)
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
