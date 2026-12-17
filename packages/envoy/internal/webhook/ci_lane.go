package webhook

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
)

// CILane publishes a CI-lane envelope on the hub's CI events stream: *bus.Client's PublishCI.
type CILane interface {
	PublishCI(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error)
}

// GitHubOption is an optional setting of GitHubHandler; the route without one takes workflow_job
// as any other event it does not record.
type GitHubOption func(*githubOptions)

type githubOptions struct {
	ciLane    CILane
	ciCounted *metrics.Counter
}

// WithCILane has GitHubHandler publish each completed workflow_job delivery on lane, the CI lane,
// and count each workflow_job delivery in counted by its action and its result (ciLaneStored and
// the other results below).
func WithCILane(lane CILane, counted *metrics.Counter) GitHubOption {
	return func(o *githubOptions) {
		o.ciLane = lane
		o.ciCounted = counted
	}
}

func githubHandlerOptions(opts []GitHubOption) githubOptions {
	var o githubOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// The results the CI lane's counter counts a workflow_job delivery under: stored by this
// delivery's publish; a duplicate, which the stream answered by its Nats-Msg-Id dedupe as a copy it
// holds; stored as a marker, the body being past the hub's max payload; skipped, an action other
// than completed, which is not published; refused, a delivery id that is no GUID (answered 422);
// and failed, a publish the stream did not confirm (answered 503), which after a lost
// acknowledgement (bus.ErrUnacknowledged) the stream may still hold.
const (
	ciLaneStored    = "stored"
	ciLaneDuplicate = "duplicate"
	ciLaneMarker    = "marker"
	ciLaneSkipped   = "skipped"
	ciLaneRefused   = "refused"
	ciLaneFailed    = "failed"
)

// ciLaneAction is the one workflow_job action the lane stores: a completed delivery carries the
// job's created, started and completed times and its steps, which the queued, in_progress and
// waiting deliveries of the same job add nothing to.
const ciLaneAction = "completed"

// ciLaneNoGUIDAnswer is the answer to a workflow_job whose X-GitHub-Delivery is no GUID.
const ciLaneNoGUIDAnswer = "X-GitHub-Delivery is no GUID: the CI lane stores a workflow_job only under GitHub's delivery GUID"

// githubDeliveryGUID reports whether delivery is a GUID in its 36-character form, as GitHub's
// X-GitHub-Delivery is. The body's signature does not cover that header, and the stream and every
// reader of it key a delivery by its GUID, so the lane stores no id GitHub could not have sent.
func githubDeliveryGUID(delivery string) bool {
	return len(delivery) == 36 && uuid.Validate(delivery) == nil
}

// publishCILane takes a workflow_job delivery, raw as GitHub sent it and payload decoded, within
// ctx, counts it by action and result, and reports whether the route goes on to answer it as any
// other delivery. An action other than completed is counted skipped and goes on unpublished. A
// completed one whose id is no GUID is answered 422, and one whose publish the stream did not
// confirm 503 with the failure logged under its delivery id, so GitHub's redelivery can send it
// again, which the stream's duplicate window keeps to one copy; neither goes
// on. A completed one is published in the envelope that carries its body whole
// (contracts.GithubWorkflowJobEnvelope) and goes on once the stream holds it, stored now or a
// duplicate of a copy it holds. An envelope past the connected server's max payload
// (bus.ErrTooLarge) is published as a marker that names the delivery without its body
// (contracts.GithubCIMarkerEnvelope), since the same body would fail again on every redelivery.
func (o githubOptions) publishCILane(ctx context.Context, w http.ResponseWriter, delivery, action string, payload map[string]any, raw []byte) bool {
	count := func(result string) {
		o.ciCounted.Inc([2]string{"action", action}, [2]string{"result", result})
	}
	if action != ciLaneAction {
		count(ciLaneSkipped)
		return true
	}
	if !githubDeliveryGUID(delivery) {
		count(ciLaneRefused)
		log.Printf("github ci lane %s delivery=%q: %s", ciLaneRefused, delivery, ciLaneNoGUIDAnswer)
		http.Error(w, ciLaneNoGUIDAnswer, http.StatusUnprocessableEntity)
		return false
	}
	input := contracts.GithubEnvelopeInput{Event: contracts.GithubWorkflowJob, Delivery: delivery, Body: payload, EventID: id.New(), TraceID: id.New()}
	result := ciLaneStored
	item := contracts.GithubWorkflowJobEnvelope(input, raw)
	ack, err := o.ciLane.PublishCI(ctx, item)
	if errors.Is(err, bus.ErrTooLarge) {
		result = ciLaneMarker
		item = contracts.GithubCIMarkerEnvelope(input, len(raw), err.Error())
		ack, err = o.ciLane.PublishCI(ctx, item)
	}
	if err != nil {
		count(ciLaneFailed)
		log.Printf("github ci lane %s delivery=%q subject=%s: %v", ciLaneFailed, delivery, item.Topic, err)
		http.Error(w, "github ci lane publish failed: "+err.Error(), http.StatusServiceUnavailable)
		return false
	}
	if ack.Duplicate && !ack.Resent {
		result = ciLaneDuplicate
	}
	count(result)
	log.Printf("github ci lane %s delivery=%q subject=%s sequence=%d", result, delivery, item.Topic, ack.Sequence)
	return true
}
