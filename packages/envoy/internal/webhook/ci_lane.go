package webhook

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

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
// as any other event it does not record, publishes workflow_run on the GitHub lane alone, and
// folds check_run into the CI record alone.
type GitHubOption func(*githubOptions)

type githubOptions struct {
	ciLane    CILane
	ciCounted *metrics.Counter
}

// WithCILane has GitHubHandler publish each CI-lane delivery, workflow_job, workflow_run or
// check_run, of every action, on lane, the CI lane, and count each in counted by its event, its
// action and its result (ciLaneStored and the other results below). A check_run the CI record takes
// (one that names a pull request) is published after the record folds it; every other delivery,
// a check_run that names no pull request among them, after the GitHub lane's publish. A check_run's
// publish is tried ciLaneFoldedTries times. A nil lane leaves the route as it is without the option.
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
// holds; stored as a marker, the body being past the hub's max payload; and the result
// failureOutcome gives a delivery the lane did not store, with `_` for a space: refused (answered
// 422), in_process (answered 503, an earlier publish of the delivery stores the one copy), or
// failed (answered 503, a publish the stream did not confirm, which after a lost acknowledgement,
// bus.ErrUnacknowledged, it may still hold).
const (
	ciLaneStored    = "stored"
	ciLaneDuplicate = "duplicate"
	ciLaneMarker    = "marker"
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

// ciLaneFoldedTries is how many times the route tries the CI-lane publish of a delivery the CI
// record has already folded (ciLaneFolded), within the request's deadline, before it answers 503:
// a 503 makes GitHub's redelivery fold the delivery again, which changes nothing, so a short lane
// failure is better taken here. Each try after the first waits ciLanePause times its number, or
// until the request ends.
const ciLaneFoldedTries = 3

// ciLanePause is the wait before the second try of a folded delivery's publish, and half the wait
// before its third.
var ciLanePause = 250 * time.Millisecond

// ciLaneFolded reports whether the route tries a CI-lane publish of event ciLaneFoldedTries times:
// check_run, which the CI record folds before the publish when the run names a pull request, so a
// 503 would only fold it again. A check_run that names none is published after the GitHub lane's
// publish, as a workflow_job or a workflow_run is, and tried the same three times.
func ciLaneFolded(event string) bool { return event == contracts.GithubCheckRun }

// publishCILane takes a CI-lane delivery of event, workflow_job, workflow_run or check_run, of any
// action, raw as GitHub sent it and payload decoded, within ctx, after the GitHub lane's publish of
// it or the CI record's fold of it, counts it by event, action and result, and reports whether the
// lane stored it, so the route goes on to answer it as any other delivery. One whose id is no
// GUID, or whose body holds no object named as its event, is refused, and one whose publish the
// stream did not confirm failed; each is logged and answered as the GitHub route's own publish is,
// as `github publish` through failures, so the listener's `webhook-refused` and `publish-failure`
// alarms count the delivery's first refusal or failure, and GitHub's redelivery can send it again,
// which the stream's duplicate window keeps to one copy. A folded delivery (ciLaneFolded) is tried
// up to ciLaneFoldedTries times before it fails; a refusal is never tried again, since every try
// would meet it. Each try that fails before the last logs `github ci lane try failed`, which no
// alarm counts.
// Every other is published in the envelope that carries its body whole
// (contracts.GithubCIEnvelope), stored now or a duplicate of a copy the stream holds. An
// envelope past the connected server's max payload (bus.ErrTooLarge) is published as a marker that
// names the delivery without its body (contracts.GithubCIMarkerEnvelope), since the same body would
// fail again on every redelivery.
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
	tries := 1
	if ciLaneFolded(event) {
		tries = ciLaneFoldedTries
	}
	input := contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: payload, EventID: id.New(), TraceID: id.New()}
	for try := 1; ; try++ {
		result, item, ack, err := o.publishCIOnce(ctx, input, raw)
		if err == nil {
			if ack.Duplicate && !ack.Resent {
				result = ciLaneDuplicate
			}
			count(result)
			log.Printf("github ci lane %s delivery=%q subject=%s sequence=%d", result, delivery, item.Topic, ack.Sequence)
			return true
		}
		if outcome, _, _ := failureOutcome(err); try >= tries || outcome == "refused" || !pauseBeforeTry(ctx, try) {
			failed(err)
			return false
		}
		log.Printf("github ci lane try failed delivery=%q event=%s try=%d of %d: %v", delivery, event, try, tries, err)
	}
}

// publishCIOnce publishes input's envelope once, or its marker where the envelope is past the
// connected server's max payload, and answers the result it is counted under when it is stored.
func (o githubOptions) publishCIOnce(ctx context.Context, input contracts.GithubEnvelopeInput, raw []byte) (string, contracts.Envelope, bus.StoredAck, error) {
	result := ciLaneStored
	item := contracts.GithubCIEnvelope(input, raw)
	ack, err := o.ciLane.PublishCI(ctx, item)
	if errors.Is(err, bus.ErrTooLarge) {
		result = ciLaneMarker
		item = contracts.GithubCIMarkerEnvelope(input, len(raw), err.Error())
		ack, err = o.ciLane.PublishCI(ctx, item)
	}
	return result, item, ack, err
}

// pauseBeforeTry waits ciLanePause times try before the next try, and reports false where ctx ends
// first, so the route answers the failure it holds.
func pauseBeforeTry(ctx context.Context, try int) bool {
	timer := time.NewTimer(ciLanePause * time.Duration(try))
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
