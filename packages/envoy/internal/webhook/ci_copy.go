package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
)

// WithCICopies enables the dedicated CI copy and receipt streams. epoch reads a
// cached stream identity; refresh is called when the copy publish fails.
func WithCICopies(on bool, epoch func() int64, refresh func(context.Context)) GitHubOption {
	return func(o *githubOptions) {
		o.ciCopyEpoch, o.refreshCICopyEpoch = nil, nil
		if on {
			o.ciCopyEpoch, o.refreshCICopyEpoch = epoch, refresh
		}
	}
}

// WithStatusApp names the App whose webhook may record and copy commit statuses.
// An empty App ID disables both paths for statuses.
func WithStatusApp(appID string) GitHubOption {
	return func(o *githubOptions) { o.statusApp = appID }
}

func githubAppWebhook(targetType, targetID, appID string) bool {
	return appID != "" && targetType == "integration" && targetID == appID
}

func (o githubOptions) carriesCopy(event, targetType, targetID string) bool {
	return o.ciCopyEpoch != nil && (event != "status" || githubAppWebhook(targetType, targetID, o.statusApp))
}

func copyIsThePublish(event string) bool {
	return event == contracts.GithubWorkflowJob || event == contracts.GithubWorkflowRun
}

type storedCIPublisher interface {
	PublishStoredEachWithin(context.Context, contracts.Envelope, string, string, func(string, bool, bool, int)) (uint64, error)
}

func (o githubOptions) publishCICopy(ctx context.Context, w http.ResponseWriter, failures *failedDeliveries, publisher Publisher,
	input contracts.GithubEnvelopeInput, raw []byte, targetType, targetID, secret string,
	published func(key string) func(topic string, duplicate, resent bool), publishedResult func(duplicate, resent bool)) (copied, ok bool) {
	if !o.carriesCopy(input.Event, targetType, targetID) {
		return false, true
	}
	input.EventID, input.TraceID = id.New(), id.New()
	item, copied := contracts.GithubCICopy(input, nil)
	if !copied {
		return false, true
	}
	fields, err := githubbody.ProjectCICopy(input.Event, raw)
	if err != nil {
		failures.deliveryFailed(w, githubPublishAction, fmt.Errorf("project the CI copy: %w", err), failedOn{input.Delivery, input.Event, item.Topic})
		return true, false
	}
	item.Payload = fields
	delivery := item
	item.Topic = contracts.GitHubCICopyReferenceStreamSubject(item.Topic)
	store, ok := publisher.(storedCIPublisher)
	if !ok {
		failures.deliveryFailed(w, githubPublishAction, errors.New("CI copies require a stored publisher"), failedOn{input.Delivery, input.Event, item.Topic})
		return true, false
	}
	copyID := ciWebhookStoreKey(secret, item.DedupeKey)
	observe := func(series *metrics.HistogramSeries) func(string, bool, bool, int) {
		logPublish := published(item.DedupeKey)
		return func(topic string, duplicate, resent bool, bytes int) {
			logPublish(topic, duplicate, resent)
			if !duplicate && bytes > 0 && series != nil {
				series.Observe(float64(bytes))
			}
		}
	}
	sizes := o.ciCopySizes[input.Event]
	// The acknowledgement only carries a stream name and sequence. Read the
	// epoch before publishing: a concurrent refresh after the acknowledgement
	// must not give this sequence the identity of a replacement stream.
	epoch := o.ciCopyEpoch()
	if epoch <= 0 && o.refreshCICopyEpoch != nil {
		o.refreshCICopyEpoch(ctx)
		epoch = o.ciCopyEpoch()
	}
	if epoch <= 0 {
		failures.deliveryFailed(w, githubPublishAction, errors.New("CI copy stream identity is unavailable"), failedOn{input.Delivery, input.Event, item.Topic})
		return true, false
	}
	sequence, err := store.PublishStoredEachWithin(ctx, item, cievidence.CopiesStream, copyID, observe(sizes[0]))
	if errors.Is(err, bus.ErrTooLarge) && !errors.Is(err, bus.ErrUnacknowledged) {
		marker := contracts.GithubCICopyMarker(item, input, len(raw), err.Error())
		sequence, err = store.PublishStoredEachWithin(ctx, marker, cievidence.CopiesStream, copyID, observe(sizes[1]))
	}
	if err != nil {
		if o.refreshCICopyEpoch != nil {
			o.refreshCICopyEpoch(ctx)
		}
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, item.Topic})
		return true, false
	}
	input.EventID, input.TraceID = id.New(), id.New()
	receipt, err := contracts.GitHubCIReceiptForCopy(input, sequence, epoch)
	if err != nil {
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, item.Topic})
		return true, false
	}
	receiptID := ciWebhookStoreKey(secret, receipt.DedupeKey)
	resultOnly := func(_ string, duplicate, resent bool, _ int) {
		publishedResult(duplicate, resent)
	}
	dispatchReceipt := contracts.GitHubCIReceiptForDispatch(item, receipt)
	if _, err = store.PublishStoredEachWithin(ctx, dispatchReceipt, cievidence.ReceiptsStream, receiptID, resultOnly); err != nil {
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, dispatchReceipt.Topic})
		return true, false
	}
	if o.ciSessionFollowers == nil {
		return true, true
	}
	followed, err := o.ciSessionFollowers(ctx, delivery.Topic)
	if err != nil {
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, delivery.Topic})
		return true, false
	}
	if followed {
		reference := contracts.GitHubCICopyReference(delivery, receipt)
		if _, err = store.PublishStoredEachWithin(ctx, reference, bus.Stream, copyID, resultOnly); err != nil {
			failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, reference.Topic})
			return true, false
		}
		if _, err = store.PublishStoredEachWithin(ctx, receipt, bus.Stream, receiptID, resultOnly); err != nil {
			failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, receipt.Topic})
			return true, false
		}
	}
	return true, true
}

func ciWebhookStoreKey(secret, key string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("envoy-ci-publish-id\x00" + key))
	return "ci-webhook." + hex.EncodeToString(mac.Sum(nil))
}

func WithCISessionFollowers(match func(context.Context, string) (bool, error)) GitHubOption {
	return func(o *githubOptions) { o.ciSessionFollowers = match }
}

func WithCICopySizeHistogram(histogram *metrics.Histogram) GitHubOption {
	return func(o *githubOptions) {
		if histogram == nil {
			return
		}
		o.ciCopySizes = map[string][2]*metrics.HistogramSeries{}
		for _, family := range []string{"workflow_job", "workflow_run", "check_run", "check_suite", "merge_group", "status", "pull_request"} {
			o.ciCopySizes[family] = [2]*metrics.HistogramSeries{
				histogram.Series([2]string{"family", family}, [2]string{"kind", "copy"}),
				histogram.Series([2]string{"family", family}, [2]string{"kind", "marker"}),
			}
		}
	}
}
