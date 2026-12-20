package receiver

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/webhookseries"
)

// The receiver's `result` values of envoy_webhook_deliveries_total (webhookseries), for a delivery
// whose signature verified: stored and duplicate for its 2xx, the outcomes DeliveriesMetric counts
// it under; ignored for a Slack url_verification answered with its challenge, which stores
// nothing; and refused for every other answer.
const (
	resultStored    = "stored"
	resultDuplicate = "duplicate"
	resultRefused   = "refused"
	resultIgnored   = "ignored"
)

// deliveryCount is a delivery whose signature verified, which counts once in the webhook
// deliveries series as the handler returns, with the listener's labels and its answer's result.
type deliveryCount struct {
	deliveries                 *webhookseries.Deliveries
	route, event, action, hook string
	size                       int
	result                     string
}

// newDeliveryCount is the count of a delivery of route with header whose body is body and whose
// signature verified, refused until its answer says otherwise. Its labels are read now, after the
// signature check and before the receiver lets an inline body's buffer go: a GitHub delivery's
// X-GitHub-Event and X-GitHub-Hook-ID as sent and the action its body gives
// (webhookseries.BodyAction), and a Slack delivery's kind (webhookseries.SlackKind) with the
// action and the hook none.
func newDeliveryCount(deliveries *webhookseries.Deliveries, route delivery.Route, header http.Header, body []byte) *deliveryCount {
	c := &deliveryCount{deliveries: deliveries, route: string(route), action: webhookseries.None, hook: webhookseries.None,
		size: len(body), result: resultRefused}
	if route == delivery.Slack {
		c.event = webhookseries.SlackKind(body)
		return c
	}
	c.event, c.hook = header.Get("X-GitHub-Event"), header.Get("X-GitHub-Hook-ID")
	c.action = webhookseries.BodyAction(c.event, body)
	return c
}

func (c *deliveryCount) count() {
	c.deliveries.Count(c.route, c.event, c.action, c.hook, c.result, c.size)
}
