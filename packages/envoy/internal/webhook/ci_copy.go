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

// WithStatusApp names appID the App whose webhook alone may deliver a `status` the route records on
// the CI records and publishes a copy of (GitHubAppWebhook): the listener's own App,
// ENVOY_MERGE_WINDOW_APP_ID (GitHubWebhook.MergeWindowAppID). A route without the option, or with
// an empty appID, records no status and publishes no status's copy. The copy carries GitHub's body
// and not the hook target headers, so no reader of it can tell afterwards which webhook delivered
// it.
func WithStatusApp(appID string) GitHubOption {
	return func(o *githubOptions) { o.statusApp = appID }
}

// GitHubAppWebhook reports whether a delivery's hook target headers, targetType and targetID, name
// the webhook of the App appID: GitHub names there the resource whose webhook sent the delivery,
// integration and the App's id for an App's webhook, a repository and its id for a repository's.
// The signature does not cover those headers, but a forged pair can only make the listener record
// or publish a status GitHub signed. An empty appID names no App.
func GitHubAppWebhook(targetType, targetID, appID string) bool {
	return appID != "" && targetType == "integration" && targetID == appID
}

// carriesCopy reports whether the route publishes the copy of a delivery of event that the hook
// targetType and targetID delivered: none while the copies are off (WithCICopies), and then every
// CI kind's, but a status's only from the App the route names (WithStatusApp).
func (o githubOptions) carriesCopy(event, targetType, targetID string) bool {
	return o.ciCopies && (event != "status" || GitHubAppWebhook(targetType, targetID, o.statusApp))
}

// copyIsThePublish reports whether a stored copy of a delivery of event is the delivery's publish,
// which makes its github delivery outcome published: a workflow_job's or a workflow_run's, whose
// copy takes the CI lane's place. Every other CI kind's outcome is what it is without the copy.
func copyIsThePublish(event string) bool {
	return event == contracts.GithubWorkflowJob || event == contracts.GithubWorkflowRun
}

type storedCIPublisher interface {
	PublishStoredEachWithin(context.Context, contracts.Envelope, time.Duration, func(string, bool, bool)) (uint64, error)
}

// publishCICopy publishes, through publisher within ctx, the copy GitHub's lane carries of the
// delivery input names whole (contracts.GithubCICopy), with an event and trace id of its own, raw
// being its body as GitHub sent it, where the route carries it (carriesCopy, from the delivery's
// hook targetType and targetID), and reports whether it published a copy and whether the route
// may go on to answer the delivery: true unless the publish failed. published gives, for the
// copy's dedupe key, what is told of each topic the copy was put on, as the route's other
// publishes are. A copy past the connected server's max payload (bus.ErrTooLarge) is published as
// the marker that names the delivery without its body (contracts.GithubCICopyMarker), since the
// same body would fail again on every redelivery. A publish that fails is logged and answered as
// the route's own publish is, as `github publish` through failures, so the listener's
// `publish-failure` and `webhook-refused` alarms count it and GitHub's redelivery can send the
// delivery again, which the stream's duplicate window keeps to one copy.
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
	// A duplicate can name a copy that already expired. Keep its original sequence; the
	// receipt's own publish time must not be passed off as the raw copy's store time.
	input.EventID, input.TraceID = id.New(), id.New()
	receipt, err := contracts.GitHubCIReceiptFor(input, sequence)
	if err == nil {
		var receiptSequence uint64
		duplicate := false
		receiptSequence, err = store.PublishStoredEachWithin(ctx, receipt, contracts.GitHubCIReceiptTTL, func(_ string, alreadyStored, _ bool) {
			duplicate = alreadyStored
		})
		// After a broker restart, an expired raw copy can be stored again while its receipt
		// still exists. That duplicate receipt already records the delivery's original copy.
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
