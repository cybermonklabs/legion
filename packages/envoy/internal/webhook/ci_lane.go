package webhook

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync/atomic"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
)

type CILane interface {
	PublishCI(ctx context.Context, item contracts.Envelope) (bus.StoredAck, error)
}

type GitHubOption func(*githubOptions)

type githubOptions struct {
	ciLane             CILane
	ciCounted          *metrics.Counter
	ciCopyEpoch        func() int64
	readCICopyEpoch    func(context.Context) (int64, error)
	ciCopyRefreshing   *atomic.Bool
	ciSessionFollowers func(context.Context, string) (bool, error)
	ciCopySizes        map[string][2]*metrics.HistogramSeries
	statusApp          string
	mergeState         MergeStateObserver
	bodies             bool
}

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

const (
	ciLaneStored    = "stored"
	ciLaneDuplicate = "duplicate"
	ciLaneMarker    = "marker"
)

type ciLaneRefusal string

func (r ciLaneRefusal) Error() string { return string(r) }

func (r ciLaneRefusal) Is(target error) bool { return target == bus.ErrRefused }

const errCILaneNoGUID ciLaneRefusal = "X-GitHub-Delivery is no GUID: the CI lane stores a delivery only under GitHub's delivery GUID"

const errCILaneNoObject ciLaneRefusal = "the body holds no object named as its X-GitHub-Event: the CI lane stores a delivery only on the subject of the object its signed body carries"

func githubDeliveryGUID(delivery string) bool {
	return len(delivery) == 36 && uuid.Validate(delivery) == nil
}

<<<<<<< 37d7e8ef4116ecbf3b122733dfbe88642ef81eb1
func (o githubOptions) publishCILane(ctx context.Context, w http.ResponseWriter, failures *failedDeliveries, delivery, targetID, event, action string, payload map[string]any, raw []byte, published func(duplicate, resent bool)) bool {
=======
func (o githubOptions) storeCILane(ctx context.Context, failures *failedDeliveries, delivery, targetID, event, action string, payload map[string]any, raw []byte, published func(duplicate, resent bool)) *refusal {
>>>>>>> 7ea4788a5b15f20e9e0ec471e05d7b1ccd4ce009
	count := func(result string) {
		o.ciCounted.Inc([2]string{"event", event}, [2]string{"action", action}, [2]string{"result", result})
	}
	failed := func(err error, topic string) *refusal {
		result, _, _ := failureOutcome(err)
		count(strings.ReplaceAll(result, " ", "_"))
		return failures.logFailure(githubPublishAction, err, failedOn{delivery, event, topic})
	}
	if !githubDeliveryGUID(delivery) {
		return failed(errCILaneNoGUID, "")
	}
	if _, ok := payload[event].(map[string]any); !ok {
		return failed(errCILaneNoObject, "")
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
		return failed(err, item.Topic)
	}
	if ack.Duplicate && !ack.Resent {
		result = ciLaneDuplicate
	}
	published(ack.Duplicate, ack.Resent)
	count(result)
	log.Printf("github ci lane %s delivery=%q target_id=%q subject=%s sequence=%d", result, delivery, targetID, item.Topic, ack.Sequence)
	return nil
}
