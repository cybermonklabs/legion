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

// CILane publishes a CI-lane envelope on the hub's CI events stream: *bus.Client's PublishCI,
// which signs it with the listener's key and answers only an acknowledgement of that stream.
type CILane interface {
	PublishCI(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error)
}

// GitHubOption configures GitHubHandler.
type GitHubOption func(*githubOptions)

type githubOptions struct {
	ciLane    CILane
	ciCounted *metrics.Counter
}

// WithCILane has GitHubHandler publish each workflow_job delivery on lane, the CI lane, and count
// each delivery in counted under the result label of CILaneResults. It declares each result's
// series at 0, so a scrape reads a refusal count before the first refusal.
func WithCILane(lane CILane, counted *metrics.Counter) GitHubOption {
	for _, result := range CILaneResults {
		counted.Declare([2]string{"result", result})
	}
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
// delivery's publish; a duplicate, which the stream answered by its Nats-Msg-Id dedupe as a copy
// it holds or one still in process under the same id; refused because the stream holds its byte
// limit (full); refused for the delivery's own reason, the same on every resend (refused: a
// delivery id that is no GUID, a body too large to publish whole, a subject NATS does not
// accept); any other failure (failed: no stream answered, a timeout, a denied grant, a closed
// store, an acknowledgement with no sequence or from another stream); and refused because the
// route has no CI lane (unconfigured: a listener started with no CI signing key).
const (
	ciLaneStored       = "stored"
	ciLaneDuplicate    = "duplicate"
	ciLaneFull         = "full"
	ciLaneRefused      = "refused"
	ciLaneFailed       = "failed"
	ciLaneUnconfigured = "unconfigured"
)

// CILaneResults are every result the CI lane's counter counts under.
var CILaneResults = []string{ciLaneStored, ciLaneDuplicate, ciLaneFull, ciLaneRefused, ciLaneFailed, ciLaneUnconfigured}

// errNoSequence is the failure of a publish the stream acknowledged with no stored sequence, which
// names no copy the stream holds.
var errNoSequence = errors.New("the CI stream acknowledged the publish with no stored sequence")

// ciLaneResult is the result a publish's answer is counted under; publishCILane passes an
// acknowledgement with no sequence as errNoSequence. A duplicate answer to the listener's own
// resend after a lost acknowledgement (ack.Resent) is stored: the call's first send stored the
// copy the resend found.
func ciLaneResult(ack bus.StoredAck, err error) string {
	switch {
	case err == nil && ack.Duplicate && !ack.Resent:
		return ciLaneDuplicate
	case err == nil:
		return ciLaneStored
	case errors.Is(err, bus.ErrCIStreamFull):
		return ciLaneFull
	case errors.Is(err, bus.ErrDuplicateInProcess):
		return ciLaneDuplicate
	case errors.Is(err, bus.ErrRefused):
		return ciLaneRefused
	}
	return ciLaneFailed
}

// ciLaneRetryAfter is the Retry-After of a delivery the full CI stream refused, as the listener's
// own routes answer a full stream: the stream takes the same message once age has made room.
const ciLaneRetryAfter = "1"

// ciLaneNoLaneAnswer is the answer to a workflow_job on a route with no CI lane (WithCILane).
const ciLaneNoLaneAnswer = "no CI lane: this listener stores no workflow_job"

// ciLaneNoGUIDAnswer is the answer to a workflow_job whose X-GitHub-Delivery is no GUID.
const ciLaneNoGUIDAnswer = "X-GitHub-Delivery is no GUID: the CI lane stores a workflow_job only under GitHub's delivery GUID"

// githubDeliveryGUID reports whether delivery is a GUID in its 36-character form, as GitHub's
// X-GitHub-Delivery is. The body's signature does not cover that header, and each reader of the
// CI lane keeps one outcome for each delivery id, so the lane stores no id GitHub could not have
// sent.
func githubDeliveryGUID(delivery string) bool {
	return len(delivery) == 36 && uuid.Validate(delivery) == nil
}

// publishCILane publishes the workflow_job delivery whose body is raw, and payload decoded, on the
// CI lane within ctx, the route's write deadline with the bus's own 5 s bound, counts it by
// result, and answers it. The route answers 2xx only when it holds a positive stored sequence on
// the CI events stream, which the publish expects (bus.Client.PublishCI): stored, or a duplicate
// of a copy the stream holds. Every other answer is non-2xx: a full stream 503 with Retry-After
// and StreamFullPrefix; a refusal 422, and any other failure 503, as every GitHub delivery's
// failure is answered (failureOutcome); and a route with no CI lane 503. GitHub does not send a
// failed delivery again by itself
// (https://docs.github.com/en/webhooks/using-webhooks/handling-failed-webhook-deliveries), so a
// delivery answered non-2xx is lost unless someone asks GitHub for it: each one this function
// answers logs a line naming its delivery id, and the counter's full, refused, failed and
// unconfigured series open the alert. A delivery whose id is no GUID is refused 422 before it is
// published. A delivery answered before the route reaches this function is not counted here and
// not logged by it: the listener's starting gate answers 503 before the route opens and logs the
// path with no delivery id, and the handler's refusals of a body it cannot read, verify or decode
// (GitHubHandler) come first.
func (o githubOptions) publishCILane(ctx context.Context, w http.ResponseWriter, delivery string, payload map[string]any, raw []byte) {
	if o.ciLane == nil {
		o.ciCounted.Inc([2]string{"result", ciLaneUnconfigured})
		log.Printf("github ci lane %s delivery=%q: %s", ciLaneUnconfigured, delivery, ciLaneNoLaneAnswer)
		http.Error(w, ciLaneNoLaneAnswer, http.StatusServiceUnavailable)
		return
	}
	if !githubDeliveryGUID(delivery) {
		o.ciCounted.Inc([2]string{"result", ciLaneRefused})
		log.Printf("github ci lane %s delivery=%q: %s", ciLaneRefused, delivery, ciLaneNoGUIDAnswer)
		http.Error(w, ciLaneNoGUIDAnswer, http.StatusUnprocessableEntity)
		return
	}
	item := contracts.GithubWorkflowJobEnvelope(contracts.GithubEnvelopeInput{
		Event:    contracts.GithubWorkflowJob,
		Delivery: delivery,
		Body:     payload,
		EventID:  id.New(),
		TraceID:  id.New(),
	}, raw)
	ack, err := o.ciLane.PublishCI(ctx, item)
	if err == nil && ack.Sequence == 0 {
		err = errNoSequence
	}
	result := ciLaneResult(ack, err)
	o.ciCounted.Inc([2]string{"result", result})
	if err == nil {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
		return
	}
	log.Printf("github ci lane %s delivery=%q subject=%s: %v", result, delivery, item.Topic, err)
	if result == ciLaneFull {
		w.Header().Set("Retry-After", ciLaneRetryAfter)
		http.Error(w, StreamFullPrefix+": "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	_, status, answer := failureOutcome(err)
	http.Error(w, answer, status)
}
