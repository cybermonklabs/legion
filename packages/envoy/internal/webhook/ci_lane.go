package webhook

import (
	"context"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
)

// CILane publishes a CI-lane envelope on the hub's CI events stream: *bus.Client's PublishCI.
type CILane interface {
	PublishCI(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error)
}

// GitHubOption configures GitHubHandler.
type GitHubOption func(*githubOptions)

type githubOptions struct {
	ciLane    CILane
	ciCounted *metrics.Counter
	ciLog     *ciLaneLog
}

// WithCILane has GitHubHandler publish each workflow_job delivery on lane, the CI lane, and count
// each delivery in counted under the result label of CILaneResults. Without it the handler
// publishes a workflow_job delivery nowhere and answers it 200, as it does every event it does not
// normalize. It declares each result's series at 0, so a scrape reads a refusal count before the
// first refusal.
func WithCILane(lane CILane, counted *metrics.Counter) GitHubOption {
	for _, result := range CILaneResults {
		counted.Declare([2]string{"result", result})
	}
	return func(o *githubOptions) {
		o.ciLane = lane
		o.ciCounted = counted
		o.ciLog = &ciLaneLog{last: map[string]time.Time{}, left: map[string]int{}}
	}
}

func githubHandlerOptions(opts []GitHubOption) githubOptions {
	var o githubOptions
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// The results the CI lane's counter counts a workflow_job delivery under: stored, a copy the
// stream had stored already (duplicate), refused because the stream holds its byte limit (full),
// refused for the delivery's own reason, the same on every resend (refused: a body too large to
// publish whole), and any other failure (failed: no stream answered, a timeout, a denied grant).
const (
	ciLaneStored    = "stored"
	ciLaneDuplicate = "duplicate"
	ciLaneFull      = "full"
	ciLaneRefused   = "refused"
	ciLaneFailed    = "failed"
)

// CILaneResults are every result the CI lane's counter counts under.
var CILaneResults = []string{ciLaneStored, ciLaneDuplicate, ciLaneFull, ciLaneRefused, ciLaneFailed}

func ciLaneResult(ack bus.StoredAck, err error) string {
	switch {
	case err == nil && ack.Duplicate && !ack.Resent:
		return ciLaneDuplicate
	case err == nil:
		return ciLaneStored
	case errors.Is(err, bus.ErrCIStreamFull):
		return ciLaneFull
	case errors.Is(err, bus.ErrRefused):
		return ciLaneRefused
	}
	return ciLaneFailed
}

// publishCILane publishes the workflow_job delivery whose body is raw, and payload decoded, on the
// CI lane within ctx, the route's write deadline with the bus's own 5 s bound, counts it by
// result, and answers 200 whatever the lane answered. The lane is the CI stream's alone: a
// delivery it did not store is no failure of the delivery, so GitHub is not told to send it again
// and the redelivery sweep does not ask for it, which at the lane's rate would spend the App's
// request budget that the other events' redeliveries need.
func (o githubOptions) publishCILane(ctx context.Context, w http.ResponseWriter, delivery string, payload map[string]any, raw []byte) {
	if o.ciLane != nil {
		item := contracts.GithubWorkflowJobEnvelope(contracts.GithubEnvelopeInput{
			Event:    contracts.GithubWorkflowJob,
			Delivery: delivery,
			Body:     payload,
			EventID:  id.New(),
			TraceID:  id.New(),
		}, raw)
		ack, err := o.ciLane.PublishCI(ctx, item)
		result := ciLaneResult(ack, err)
		o.ciCounted.Inc([2]string{"result", result})
		if err != nil {
			o.ciLog.failed(result, delivery, item.Topic, err)
		}
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

// ciLaneLogEvery is the least time between two lines of one result: at the lane's rate a full
// stream would otherwise write tens of lines a second, and the counter already counts each.
const ciLaneLogEvery = time.Minute

// ciLaneLog writes one line for a CI-lane failure of each result at most once in ciLaneLogEvery,
// naming how many of that result it left out since its last line.
type ciLaneLog struct {
	mu   sync.Mutex
	last map[string]time.Time
	left map[string]int
}

func (l *ciLaneLog) failed(result, delivery, subject string, err error) {
	l.mu.Lock()
	now := time.Now()
	if now.Sub(l.last[result]) < ciLaneLogEvery {
		l.left[result]++
		l.mu.Unlock()
		return
	}
	left := l.left[result]
	l.last[result], l.left[result] = now, 0
	l.mu.Unlock()
	log.Printf("github ci lane %s delivery=%q subject=%s left_out_since_last_line=%d: %v", result, delivery, subject, left, err)
}
