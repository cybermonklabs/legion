package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"reflect"
	"strings"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
)

// CILane publishes a CI-lane envelope on the hub's CI events stream, publishes it again under its
// republish id, and reads the copy that stream holds at a sequence: *bus.Client's PublishCI,
// RepublishCI and StoredCI.
type CILane interface {
	PublishCI(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error)
	RepublishCI(ctx context.Context, item contracts.Envelope, planted uint64) (bus.StoredAck, error)
	StoredCI(ctx context.Context, seq uint64) (bus.StoredMessage, error)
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
// 503, each of ciLaneChecks copies a duplicate acknowledgement named was not the route's own), or
// failed (answered 503, a publish the stream did not confirm, which after a lost acknowledgement,
// bus.ErrUnacknowledged, it may still hold).
const (
	ciLaneStored      = "stored"
	ciLaneDuplicate   = "duplicate"
	ciLaneRepublished = "republished"
	ciLaneMarker      = "marker"
)

// ciLaneChecks is how many copies a delivery's duplicate acknowledgements may name before the
// route gives up on it: the first publish's, and each republish's while the stream answers it as a
// duplicate again. Each check is one read of the stream and each republish one publish, each under
// the bus's own bound of 2 s, so in the worst case the route answers after GitHub's 10 s wait;
// GitHub then counts the delivery failed, and Dispatch's redelivery sweep has it sent again.
const ciLaneChecks = 3

// errCILaneUnsettled fails a delivery whose publish under its GUID, and each republish after it,
// the stream answered as a duplicate of a copy that is not the route's own, ciLaneChecks times: a
// user planted each id ahead of the route. The route answers it 503 and logs it `maybe stored`,
// which no alarm counts (failureOutcome), and GitHub's redelivery sends it again.
var errCILaneUnsettled = errors.New("the CI events stream answered each publish of the delivery as a duplicate of a copy that is not this route's own")

// ciLaneDirectGetHeaders are the headers the server sets on a copy it stores from a direct get's
// answer or a stream's republish, naming the stream, the subject, the sequence and the time of the
// message copied. No publish of the route carries one.
var ciLaneDirectGetHeaders = []string{nats.JSStream, nats.JSSubject, nats.JSSequence, nats.JSTimeStamp}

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
// The stream's duplicate window also counts the copies the server stores from a direct get or a
// pull delivery, which keep the headers their requester wrote, so a user that may not publish on
// the lane can plant a delivery's GUID there, read from the GitHub lane's copy, before this
// publish. So every duplicate acknowledgement is checked, one that answers the bus's own resend
// (Resent) among them, since a user can plant the id while the connection is down: the route reads
// the copy it names (ciLaneForeignCopy). Its own copy is an earlier attempt of the delivery whose
// answer was lost, a duplicate as before, or under Resent this publish's first send, stored. Any
// other is logged at WARN, and the envelope is published again under its republish id
// (contracts.CIRepublishMsgID), which readers take as the envelope's own and dedupe by its key; a
// republish answered as a duplicate is checked the same way, ciLaneChecks checks in all, after
// which the delivery fails maybe stored (errCILaneUnsettled). A read that fails is a failed
// publish, answered 503.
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
	if err != nil {
		failed(err)
		return false
	}
	msgID := item.SourceEventID
	for checks := 1; ack.Duplicate; checks++ {
		var why string
		stored, err := o.ciLane.StoredCI(ctx, ack.Sequence)
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
			why = "the stream holds no message at that sequence"
		case err != nil:
			failed(fmt.Errorf("read the copy at sequence %d of a duplicate acknowledgement: %w", ack.Sequence, err))
			return false
		default:
			why = ciLaneForeignCopy(stored, item, msgID)
		}
		if why == "" {
			if !ack.Resent && result != ciLaneRepublished {
				result = ciLaneDuplicate
			}
			break
		}
		if checks == ciLaneChecks {
			failed(fmt.Errorf("%w: the copy at sequence %d under %q, the last of %d checked: %s", errCILaneUnsettled, ack.Sequence, msgID, ciLaneChecks, why))
			return false
		}
		planted := ack.Sequence
		msgID = contracts.CIRepublishMsgID(item.SourceEventID, planted)
		log.Printf("WARN github ci lane republished delivery=%q subject=%s planted_sequence=%d msg_id=%q: the copy the publish was answered a duplicate of is not this route's own: %s",
			delivery, item.Topic, planted, msgID, why)
		if ack, err = o.ciLane.RepublishCI(ctx, item, planted); err != nil {
			failed(err)
			return false
		}
		result = ciLaneRepublished
	}
	count(result)
	log.Printf("github ci lane %s delivery=%q subject=%s sequence=%d", result, delivery, item.Topic, ack.Sequence)
	return true
}

// ciLaneForeignCopy says why stored, the copy the CI events stream answered a publish of item under
// msgID as a duplicate of, is not the route's own, or answers "" where it is. The route's own copy,
// an earlier attempt of the delivery whose answer was lost, carries no direct-get header and msgID
// as its Nats-Msg-Id, is stored on item's topic, and holds item's envelope in every field but the
// event id, the trace id and the time, which are the earlier attempt's own. A copy a user planted
// that holds the same envelope under the same id carries the same fact under the same dedupe key,
// which readers apply once.
func ciLaneForeignCopy(stored bus.StoredMessage, item contracts.Envelope, msgID string) string {
	for _, name := range ciLaneDirectGetHeaders {
		if stored.Header.Get(name) != "" {
			return "it carries " + name + ", which the server sets on a copy of a direct get or a republish"
		}
	}
	if stored.MsgID != msgID {
		return fmt.Sprintf("its Nats-Msg-Id is %q", stored.MsgID)
	}
	if stored.Subject != item.Topic {
		return "it is stored on " + stored.Subject
	}
	var held contracts.Envelope
	if err := json.Unmarshal(stored.Data, &held); err != nil {
		return "its body is no envelope"
	}
	if held.SourceEventID != item.SourceEventID {
		return fmt.Sprintf("its envelope's source_event_id is %q", held.SourceEventID)
	}
	if held.Payload != item.Payload {
		return "its envelope's payload is not the delivery's"
	}
	held.EventID, held.TraceID, held.IssuedAt = item.EventID, item.TraceID, item.IssuedAt
	if !reflect.DeepEqual(held, item) {
		return "its envelope differs from the delivery's in a field other than its event id, trace id and time"
	}
	return ""
}
