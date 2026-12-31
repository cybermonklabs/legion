package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
)

// WithCICopies enables the dedicated CI copy and receipt streams. epoch returns
// the cached identity of the copy stream, bus.StreamEpoch of its creation time,
// or 0 when none is known. read asks the stream's leader for the identity of
// the stream that exists when it answers (0 when there is none). It must send
// its own request even while another read is in progress, since each copy calls
// it after the copy's acknowledgement. read may update the cache that epoch
// returns: the listener's read does so only when no other read holds the
// cache's lock, so the cache can lag the answer of a concurrent read.
func WithCICopies(on bool, epoch func() int64, read func(context.Context) (int64, error)) GitHubOption {
	return func(o *githubOptions) {
		o.ciCopyEpoch, o.readCICopyEpoch, o.ciCopyRefreshing = nil, nil, nil
		if on {
			o.ciCopyEpoch, o.readCICopyEpoch, o.ciCopyRefreshing = epoch, read, new(atomic.Bool)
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

type ciCopy struct {
	store             storedCIPublisher
	delivery, receipt contracts.Envelope
	copyID, receiptID string
}

func (o githubOptions) storeCICopy(ctx context.Context, failures *failedDeliveries, publisher Publisher,
	input contracts.GithubEnvelopeInput, raw []byte, targetType, targetID, secret string,
	published func(key string) func(topic string, duplicate, resent bool), publishedResult func(duplicate, resent bool)) (*ciCopy, *refusal) {
	if !o.carriesCopy(input.Event, targetType, targetID) {
		return nil, nil
	}
	// A delivery that GitHub sends again keeps its event id, so that a host knows its message also where only the first
	// attempt stored the copy and only the second one its reference.
	copyID := ciWebhookStoreKey(secret, contracts.GithubCICopyDedupeKey(input.Delivery))
	input.EventID, input.TraceID = id.Keyed(copyID), id.New()
	item, copied := contracts.GithubCICopy(input, raw)
	if !copied {
		return nil, nil
	}
	delivery := item
	item.Topic = contracts.GitHubCICopyReferenceStreamSubject(item.Topic)
	failed := func(err error, topic string) (*ciCopy, *refusal) {
		return nil, failures.logFailure(githubPublishAction, err, failedOn{input.Delivery, input.Event, topic})
	}
	store, ok := publisher.(storedCIPublisher)
	if !ok || o.readCICopyEpoch == nil {
		return failed(errors.New("CI copies require a stored publisher and a read of the copy stream's epoch"), item.Topic)
	}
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
	// The acknowledgement names the stream and the sequence, not which
	// incarnation of the stream (its creation epoch) took the copy. A cached
	// epoch can predate a replacement, and a read alone can finish after one.
	// So take the epoch before the publish and ask the stream's leader again after the
	// acknowledgement: a deleted stream never returns, so the same epoch on both
	// sides is the stream that took this sequence. Otherwise answer 503, store
	// no receipt, and let the redelivery copy the delivery again.
	epoch := o.ciCopyEpoch()
	var err error
	if epoch <= 0 {
		epoch, err = o.readCICopyEpoch(ctx)
	}
	if epoch <= 0 {
		if err == nil {
			err = errors.New("CI copy stream identity is unavailable")
		}
		return failed(err, item.Topic)
	}
	sequence, err := store.PublishStoredEachWithin(ctx, item, cievidence.CopiesStream, copyID, observe(sizes[0]))
	if errors.Is(err, bus.ErrTooLarge) && !errors.Is(err, bus.ErrUnacknowledged) {
		marker := contracts.GithubCICopyMarker(item, input, len(raw), err.Error())
		sequence, err = store.PublishStoredEachWithin(ctx, marker, cievidence.CopiesStream, copyID, observe(sizes[1]))
	}
	if err != nil {
		// A failed publish can follow a replacement, so read the epoch again.
		o.refreshAfterFailedCopy(ctx)
		return failed(err, item.Topic)
	}
	if after, err := o.readCICopyEpoch(ctx); err != nil || after != epoch {
		if err == nil {
			err = fmt.Errorf("CI copy stream was replaced during the publish: epoch %d before it, %d after its acknowledgement", epoch, after)
		}
		return failed(err, item.Topic)
	}
	input.EventID, input.TraceID = id.New(), id.New()
	receipt, err := contracts.GitHubCIReceiptForCopy(input, sequence, epoch)
	if err != nil {
		return failed(err, item.Topic)
	}
	receiptID := ciWebhookStoreKey(secret, receipt.DedupeKey)
	dispatchReceipt := contracts.GitHubCIReceiptForDispatch(item, receipt)
	if _, err = store.PublishStoredEachWithin(ctx, dispatchReceipt, cievidence.ReceiptsStream, receiptID, resultOnly(publishedResult)); err != nil {
		return failed(err, dispatchReceipt.Topic)
	}
	return &ciCopy{store: store, delivery: delivery, receipt: receipt, copyID: copyID, receiptID: receiptID}, nil
}

func resultOnly(publishedResult func(duplicate, resent bool)) func(string, bool, bool, int) {
	return func(_ string, duplicate, resent bool, _ int) { publishedResult(duplicate, resent) }
}

func (o githubOptions) tellCIFollowers(ctx context.Context, w http.ResponseWriter, failures *failedDeliveries, stored *ciCopy,
	event, delivery string, publishedResult func(duplicate, resent bool)) bool {
	if selectedControl == "reference-names-no-place" {
		return o.tellCIFollowersControlReferenceNamesNoPlace(ctx, w, failures, stored, event, delivery, publishedResult)
	}
	if stored == nil || o.ciSessionFollowers == nil {
		return true
	}
	followed, err := o.ciSessionFollowers(ctx, stored.delivery.Topic)
	if err != nil {
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{delivery, event, stored.delivery.Topic})
		return false
	}
	if !followed {
		return true
	}
	// Once the copy's body is gone, a session that follows both is sent the receipt alone. So no reference may stand in the
	// stream without its receipt. A delivery that GitHub sends again gets the place of its first receipt from the server.
	place, err := stored.store.PublishStoredEachWithin(ctx, stored.receipt, bus.Stream, stored.receiptID, resultOnly(publishedResult))
	if err != nil {
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{delivery, event, stored.receipt.Topic})
		return false
	}
	reference, err := contracts.GitHubCICopyReference(stored.delivery, stored.receipt, place)
	if err == nil {
		_, err = stored.store.PublishStoredEachWithin(ctx, reference, bus.Stream, stored.copyID, resultOnly(publishedResult))
	}
	if err != nil {
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{delivery, event, stored.delivery.Topic})
		return false
	}
	return true
}

// refreshAfterFailedCopy reads the copy stream's epoch after a copy publish
// failed, since the failure can follow a replacement of the stream. The 503
// waits for the read, so the read keeps to the deadline of the stores. While NATS
// is unreachable every publish fails and every read waits its whole timeout,
// so at most one of these reads runs at a time; a failure during it sends none.
func (o githubOptions) refreshAfterFailedCopy(ctx context.Context) {
	if o.ciCopyRefreshing == nil || !o.ciCopyRefreshing.CompareAndSwap(false, true) {
		return
	}
	defer o.ciCopyRefreshing.Store(false)
	_, _ = o.readCICopyEpoch(ctx)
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

func (o githubOptions) tellCIFollowersControlReferenceNamesNoPlace(ctx context.Context, w http.ResponseWriter, failures *failedDeliveries, stored *ciCopy,
	event, delivery string, publishedResult func(duplicate, resent bool)) bool {
	if stored == nil || o.ciSessionFollowers == nil {
		return true
	}
	followed, err := o.ciSessionFollowers(ctx, stored.delivery.Topic)
	if err != nil {
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{delivery, event, stored.delivery.Topic})
		return false
	}
	if !followed {
		return true
	}
	// Once the copy's body is gone, a session that follows both is sent the receipt alone. So no reference may stand in the
	// stream without its receipt. A delivery that GitHub sends again gets the place of its first receipt from the server.
	place, err := stored.store.PublishStoredEachWithin(ctx, stored.receipt, bus.Stream, stored.receiptID, resultOnly(publishedResult))
	if err != nil {
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{delivery, event, stored.receipt.Topic})
		return false
	}
	reference, err := contracts.GitHubCICopyReference(stored.delivery, stored.receipt, 0*place)
	if err == nil {
		_, err = stored.store.PublishStoredEachWithin(ctx, reference, bus.Stream, stored.copyID, resultOnly(publishedResult))
	}
	if err != nil {
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{delivery, event, stored.delivery.Topic})
		return false
	}
	return true
}
