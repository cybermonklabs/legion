package webhook

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
)

// WithCICopies has GitHubHandler publish, when on is true, the copy of each CI delivery on
// GitHub's lane (publishCICopy), as ENVOY_GITHUB_CI_COPIES asks (GitHubWebhook.CICopies). Off, or
// without the option, the route publishes no copy, and each delivery publishes only its other
// envelopes.
func WithCICopies(on bool) GitHubOption {
	return func(o *githubOptions) { o.ciCopies = on }
}

// WithStatusApp names appID the App whose webhook alone may deliver a `status` the route publishes
// a copy of (githubAppWebhook): the merge window's App, ENVOY_MERGE_WINDOW_APP_ID
// (GitHubWebhook.MergeWindowAppID). A route without the option, or with an empty appID, publishes
// no status's copy. The copy carries GitHub's body and not the hook target headers, so no reader of
// it can tell afterwards which webhook delivered it.
func WithStatusApp(appID string) GitHubOption {
	return func(o *githubOptions) { o.statusApp = appID }
}

func githubAppWebhook(targetType, targetID, appID string) bool {
	return appID != "" && targetType == "integration" && targetID == appID
}

func (o githubOptions) carriesCopy(event, targetType, targetID string) bool {
	return o.ciCopies && (event != "status" || githubAppWebhook(targetType, targetID, o.statusApp))
}

func copyIsThePublish(event string) bool {
	return event == contracts.GithubWorkflowJob || event == contracts.GithubWorkflowRun
}

type storedCIPublisher interface {
	PublishStoredEachWithin(context.Context, contracts.Envelope, time.Duration, func(string, bool, bool)) (uint64, error)
}

func (o githubOptions) publishCICopy(ctx context.Context, w http.ResponseWriter, failures *failedDeliveries, publisher Publisher,
	input contracts.GithubEnvelopeInput, raw []byte, targetType, targetID string,
	published func(key string) func(topic string, duplicate, resent bool)) (copied, ok bool) {
	if !o.carriesCopy(input.Event, targetType, targetID) {
		return false, true
	}
	input.EventID, input.TraceID = id.New(), id.New()
	item, copied := contracts.GithubCICopy(input, raw)
	if !copied {
		return false, true
	}
	store, ok := publisher.(storedCIPublisher)
	if !ok {
		failures.deliveryFailed(w, githubPublishAction, errors.New("CI copies require a stored publisher"), failedOn{input.Delivery, input.Event, item.Topic})
		return true, false
	}
	sequence, err := store.PublishStoredEachWithin(ctx, item, contracts.GitHubCICopyTTL, published(item.DedupeKey))
	if errors.Is(err, bus.ErrTooLarge) && !errors.Is(err, bus.ErrUnacknowledged) {
		marker := contracts.GithubCICopyMarker(item, input, len(raw), err.Error())
		sequence, err = store.PublishStoredEachWithin(ctx, marker, contracts.GitHubCICopyTTL, published(marker.DedupeKey))
	}
	if err != nil {
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, item.Topic})
		return true, false
	}
	input.EventID, input.TraceID = id.New(), id.New()
	receipt, err := contracts.GitHubCIReceiptFor(input, sequence)
	if err == nil {
		var receiptSequence uint64
		duplicate := false
		receiptSequence, err = store.PublishStoredEachWithin(ctx, receipt, contracts.GitHubCIReceiptTTL, func(_ string, alreadyStored, _ bool) {
			duplicate = alreadyStored
		})
		if err == nil && (receiptSequence == 0 || !duplicate && receiptSequence <= sequence) {
			err = fmt.Errorf("CI receipt sequence %d does not follow raw copy sequence %d", receiptSequence, sequence)
		}
	}
	if err != nil {
		topic := receipt.Topic
		if topic == "" {
			topic = item.Topic
		}
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, topic})
		return true, false
	}
	return true, true
}
