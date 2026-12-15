package webhook

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
)

// CILane publishes a CI-lane envelope on the hub's CI events stream: *bus.Client's PublishCI,
// whose acknowledgement is that stream's alone (it publishes expecting the stream).
type CILane interface {
	PublishCI(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error)
}

// GitHubOption configures GitHubHandler.
type GitHubOption func(*githubOptions)

type githubOptions struct {
	ciLane     CILane
	ciCounted  *metrics.Counter
	copyRuns   bool
	copyCounts *metrics.Counter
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

// WithCIRunCopies keeps the job counter separate: a steady stream of
// workflow runs must not make a missing workflow_job subscription look live.
func WithCIRunCopies(counted *metrics.Counter) GitHubOption {
	for _, event := range []string{"workflow_run", "check_run"} {
		for _, result := range CILaneResults {
			counted.Declare([2]string{"event", event}, [2]string{"result", result})
		}
	}
	return func(o *githubOptions) {
		o.copyRuns = true
		o.copyCounts = counted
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
// limit (full); refused for the delivery's own reason, the same on every resend (refused: a body
// too large to publish whole, a subject NATS does not accept); and any other failure (failed: no
// stream answered, a timeout, a denied grant, a closed store, an acknowledgement with no
// sequence).
const (
	ciLaneStored    = "stored"
	ciLaneDuplicate = "duplicate"
	ciLaneFull      = "full"
	ciLaneRefused   = "refused"
	ciLaneFailed    = "failed"
)

// CILaneResults are every result the CI lane's counter counts under.
var CILaneResults = []string{ciLaneStored, ciLaneDuplicate, ciLaneFull, ciLaneRefused, ciLaneFailed}

// errNoSequence is the failure of a publish the stream acknowledged with no stored sequence, which
// names no copy the stream holds.
var errNoSequence = errors.New("the CI stream acknowledged the publish with no stored sequence")

// ciLaneResult is the result a publish's answer is counted under; finishGitHub passes an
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
// own routes answer a full stream (dispatch://INFRA-7052/spec#b-storage-full-refuses): the stream
// takes the same message once age has made room.
const ciLaneRetryAfter = "1"

// finishGitHub runs after the ordinary notification or CI record succeeded,
// including when that path deliberately filters the event. A failed copy
// must remain eligible for redelivery. The same delivery GUID identifies
// both attempts, even if the first publish succeeded but its reply was lost.
// Only publishes made here enter the counters. Startup refusals and invalid
// requests never reach this point.
func (o githubOptions) finishGitHub(ctx context.Context, w http.ResponseWriter, event, delivery string, payload map[string]any, raw []byte) {
	if event != contracts.GithubWorkflowJob && !(o.copyRuns && (event == "workflow_run" || event == "check_run")) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
		return
	}
	if o.ciLane == nil {
		log.Printf("github ci lane unconfigured delivery=%q event=%q", delivery, event)
		http.Error(w, "no CI lane configured", http.StatusServiceUnavailable)
		return
	}
	item := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{
		Event:    event,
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
	if event == contracts.GithubWorkflowJob {
		o.ciCounted.Inc([2]string{"result", result})
	} else {
		o.copyCounts.Inc([2]string{"event", event}, [2]string{"result", result})
	}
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
