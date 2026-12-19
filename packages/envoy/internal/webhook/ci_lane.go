package webhook

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
)

// CILane publishes a CI-lane envelope on the hub's CI events stream and settles a duplicate
// answer to that publish: *bus.Client's PublishCI and SettleCIDuplicate.
type CILane interface {
	PublishCI(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error)
	SettleCIDuplicate(ctx context.Context, item contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, bool, error)
}

// GitHubOption is an optional setting of GitHubHandler; the route without one takes workflow_job
// as any other event it does not record, and publishes workflow_run on the GitHub lane alone.
type GitHubOption func(*githubOptions)

type githubOptions struct {
	ciLane    CILane
	ciCounted *metrics.Counter
}

// WithCILane has GitHubHandler publish each CI-lane delivery, workflow_job or workflow_run, of
// every action, on lane, the CI lane, after the GitHub lane's publish, and count each in counted
// by its event, its action and its result (ciLaneStored and the other results below). A nil lane
// leaves the route as it is without the option.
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

// The results the CI lane's counter counts a CI-lane delivery under: stored by this
// delivery's publish; a duplicate, which the stream answered by its Nats-Msg-Id dedupe as a copy it
// holds, and which is the route's own; republished, the stream having answered a publish as a
// duplicate of a copy that is not the route's own, and stored under the delivery's republish id;
// stored as a marker, the body being past the hub's max payload; and the result failureOutcome
// gives a delivery the lane did not store, with `_` for a space: refused (answered 422), in_process
// (answered 503, an earlier publish of the delivery stores the one copy), maybe_stored (answered
// 503, bus.ErrPlantedDuplicate: every copy a duplicate answer named was not the route's own), or
// failed (answered 503, a publish the stream did not confirm, which after a lost acknowledgement,
// bus.ErrUnacknowledged, it may still hold).
const (
	ciLaneStored      = "stored"
	ciLaneDuplicate   = "duplicate"
	ciLaneRepublished = "republished"
	ciLaneMarker      = "marker"
)

// ciLaneRefusal is a bus.ErrRefused of the CI lane's own, so the route logs and answers it as any
// refused publish (failureOutcome).
type ciLaneRefusal string

func (r ciLaneRefusal) Error() string { return string(r) }

func (r ciLaneRefusal) Is(target error) bool { return target == bus.ErrRefused }

const errCILaneNoGUID ciLaneRefusal = "X-GitHub-Delivery is no GUID: the CI lane stores a delivery only under GitHub's delivery GUID"

// errCILaneNoObject refuses a body that holds no object named as its X-GitHub-Event: the signature
// does not cover that header, and the lane's subject names the event, so a signed workflow_job body
// sent again as workflow_run would land on the runs' subject.
const errCILaneNoObject ciLaneRefusal = "the body holds no object named as its X-GitHub-Event: the CI lane stores a delivery only on the subject of the object its signed body carries"

// githubDeliveryGUID reports whether delivery is a GUID in its 36-character form, as GitHub's
// X-GitHub-Delivery is. The body's signature does not cover that header, and the stream and every
// reader of it key a delivery by its GUID, so the lane stores no id GitHub could not have sent.
func githubDeliveryGUID(delivery string) bool {
	return len(delivery) == 36 && uuid.Validate(delivery) == nil
}

// publishCILane takes a CI-lane delivery of event, workflow_job or workflow_run, of any action, raw
// as GitHub sent it and payload decoded, within ctx, after the GitHub lane's publish of it, counts
// it by event, action and result, and reports whether the lane stored it, so the route goes on to
// answer it as any other delivery. One whose id is no GUID, or whose body holds no object named as
// its event, is refused, and one whose publish the stream did not confirm failed; each is logged
// and answered as the GitHub route's own publish is, as `github publish` through failures, so the
// listener's `webhook-refused` and `publish-failure` alarms count the delivery's first refusal or
// failure, and GitHub's redelivery can send it again, which the stream's duplicate window keeps to
// one copy.
// Every other is published in the envelope that carries its body whole
// (contracts.GithubCIEnvelope), stored now or a duplicate of a copy the stream holds. An
// envelope past the connected server's max payload (bus.ErrTooLarge) is published as a marker that
// names the delivery without its body (contracts.GithubCIMarkerEnvelope), since the same body would
// fail again on every redelivery.
//
// A duplicate answer is settled by bus.Client.SettleCIDuplicate: the stream's duplicate window
// also counts the copies the server stores from another user's direct get or pull delivery, which
// keep the headers that user wrote, so the copy each duplicate answer names is read, and one that is
// not the route's own is logged at WARN and the envelope published again under its republish id.
// The delivery is counted republished where that happened; else duplicate where the stream held
// the route's own earlier copy, an earlier attempt whose answer was lost; else as published, a
// Resent duplicate of its own first send among them. A read or a republish that fails is answered
// as a failed publish, and bus.ErrPlantedDuplicate as maybe stored (failureOutcome).
func (o githubOptions) publishCILane(ctx context.Context, w http.ResponseWriter, failures *failedDeliveries, delivery, event, action string, payload map[string]any, raw []byte) bool {
	count := func(result string) {
		o.ciCounted.Inc([2]string{"event", event}, [2]string{"action", action}, [2]string{"result", result})
	}
	failed := func(err error) {
		result, _, _ := failureOutcome(err)
		count(strings.ReplaceAll(result, " ", "_"))
		failures.deliveryFailed(w, delivery, githubPublishAction, err)
	}
	if !githubDeliveryGUID(delivery) {
		failed(errCILaneNoGUID)
		return false
	}
	if _, ok := payload[event].(map[string]any); !ok {
		failed(errCILaneNoObject)
		return false
	}
	input := contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: payload, EventID: id.New(), TraceID: id.New()}
	result := ciLaneStored
	item := contracts.GithubCIEnvelope(input, raw)
	ack, err := o.ciLane.PublishCI(ctx, item)
	if errors.Is(err, bus.ErrTooLarge) {
		result = ciLaneMarker
		item = contracts.GithubCIMarkerEnvelope(input, len(raw), err.Error())
		ack, err = o.ciLane.PublishCI(ctx, item)
	}
	republished := false
	if err == nil {
		ack, republished, err = o.ciLane.SettleCIDuplicate(ctx, item, ack)
	}
	if err != nil {
		failed(err)
		return false
	}
	switch {
	case republished:
		result = ciLaneRepublished
	case ack.Duplicate && !ack.Resent:
		result = ciLaneDuplicate
	}
	count(result)
	log.Printf("github ci lane %s delivery=%q subject=%s sequence=%d", result, delivery, item.Topic, ack.Sequence)
	return true
}
