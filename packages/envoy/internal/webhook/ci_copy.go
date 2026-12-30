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
// the cached identity of the copy stream, or 0 when none is known. Each attempt
// reads the stream's last sequence and stores a receipt naming the next sequence
// before publishing the copy. read asks the stream's leader for its epoch and
// may update the cache. It must send its own request after each copy's
// acknowledgement even while another read is in progress. The listener answers
// 200 only after both writes and confirmation that the copy's epoch still matches.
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
	PublishStoredOnceWithin(context.Context, contracts.Envelope, string) (uint64, error)
	CIStreamInfo(context.Context, string) (bus.NotificationStreamState, error)
}

func (o githubOptions) publishCICopy(ctx context.Context, w http.ResponseWriter, failures *failedDeliveries, publisher Publisher,
	input contracts.GithubEnvelopeInput, raw []byte, targetType, targetID, secret string,
	published func(key string) func(topic string, duplicate, resent bool), publishedResult func(duplicate, resent bool)) (copied, ok bool) {
	if !o.carriesCopy(input.Event, targetType, targetID) {
		return false, true
	}
	input.EventID, input.TraceID = id.New(), id.New()
	item, copied := contracts.GithubCICopy(input, raw)
	if !copied {
		return false, true
	}
	delivery := item
	item.Topic = contracts.GitHubCICopyReferenceStreamSubject(item.Topic)
	store, ok := publisher.(storedCIPublisher)
	if !ok || o.readCICopyEpoch == nil {
		failures.deliveryFailed(w, githubPublishAction, errors.New("CI copies require a stored publisher and a read of the copy stream's epoch"), failedOn{input.Delivery, input.Event, item.Topic})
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
	epoch := o.ciCopyEpoch()
	var err error
	if epoch <= 0 {
		epoch, err = o.readCICopyEpoch(ctx)
	}
	if epoch <= 0 {
		if err == nil {
			err = errors.New("CI copy stream identity is unavailable")
		}
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, item.Topic})
		return true, false
	}
	stream, err := store.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err == nil && stream.Epoch != epoch {
		o.refreshAfterFailedCopy(ctx)
		err = fmt.Errorf("CI copy stream epoch changed from %d to %d before storing the receipt", epoch, stream.Epoch)
	}
	if err != nil {
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, item.Topic})
		return true, false
	}
	if !publishCIReceipt(ctx, w, failures, store, input, item, stream.LastSeq+1, epoch, o.ciReceiptsRefused) {
		return true, false
	}
	sequence, err := store.PublishStoredEachWithin(ctx, item, cievidence.CopiesStream, copyID, observe(sizes[0]))
	if errors.Is(err, bus.ErrTooLarge) && !errors.Is(err, bus.ErrUnacknowledged) {
		marker := contracts.GithubCICopyMarker(item, input, len(raw), err.Error())
		sequence, err = store.PublishStoredEachWithin(ctx, marker, cievidence.CopiesStream, copyID, observe(sizes[1]))
	}
	if err != nil {
		// A failed publish can follow a replacement, so read the epoch again.
		o.refreshAfterFailedCopy(ctx)
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, item.Topic})
		return true, false
	}
	if after, err := o.readCICopyEpoch(ctx); err != nil || after != epoch {
		if err == nil {
			err = fmt.Errorf("CI copy stream was replaced during the publish: epoch %d before it, %d after its acknowledgement", epoch, after)
		}
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, item.Topic})
		return true, false
	}
	receiptID := ciWebhookStoreKey(secret, contracts.GitHubCIReceiptDedupeKey(input.Delivery))
	resultOnly := func(_ string, duplicate, resent bool, _ int) {
		publishedResult(duplicate, resent)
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
		input.EventID, input.TraceID = id.New(), id.New()
		receipt, err := contracts.GitHubCIReceiptForCopy(input, sequence, epoch)
		if err != nil {
			failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, item.Topic})
			return true, false
		}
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

// CIReceiptStoredBudget bounds the record a file-backed ENVOY_CI_RECEIPTS keeps for one receipt,
// the size that stream's limits are sized by. A repository name GitHub allows or a long status
// context can make a receipt larger than the recorded deliveries' receipts.
const CIReceiptStoredBudget = 1027

type ciReceiptOverBudget int

func (b ciReceiptOverBudget) Error() string {
	return fmt.Sprintf("the CI receipt would store %d bytes, over the receipt stream's %d-byte budget", int(b), CIReceiptStoredBudget)
}

// Is makes the refusal bus.ErrRefused: the same delivery is refused each time, so it is answered
// 422 like a message the broker refuses, not 503, which asks for a retry that cannot succeed.
func (ciReceiptOverBudget) Is(target error) bool { return target == bus.ErrRefused }

// publishCIReceipt stores the delivery's receipt in ENVOY_CI_RECEIPTS before its copy. A receipt
// whose stored record would pass CIReceiptStoredBudget is refused before it is sent and counted
// (refused), and the delivery is answered 422, so its copy is not stored either: no copy is stored
// without the receipt that names it, which a covered loss range relies on.
func publishCIReceipt(ctx context.Context, w http.ResponseWriter, failures *failedDeliveries, store storedCIPublisher,
	input contracts.GithubEnvelopeInput, item contracts.Envelope, sequence uint64, epoch int64, refused *metrics.FixedCounter) bool {
	input.EventID, input.TraceID = id.New(), id.New()
	receipt, err := contracts.GitHubCIReceiptFirstForCopy(input, sequence, epoch)
	if err != nil {
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, item.Topic})
		return false
	}
	dispatchReceipt := contracts.GitHubCIReceiptForDispatch(item, receipt)
	stored, err := bus.StoredOnceFileBytes(dispatchReceipt, cievidence.ReceiptsStream)
	if err == nil && stored > CIReceiptStoredBudget {
		refused.Inc()
		err = ciReceiptOverBudget(stored)
	}
	if err == nil {
		_, err = store.PublishStoredOnceWithin(ctx, dispatchReceipt, cievidence.ReceiptsStream)
	}
	if err != nil {
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, dispatchReceipt.Topic})
		return false
	}
	return true
}

// refreshAfterFailedCopy reads the copy stream's epoch after a publish failure
// or a pre-publish epoch mismatch. The 503 waits for the read within the request
// deadline. Concurrent failures send at most one refresh at a time.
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

// WithCIReceiptsRefused counts the receipts the listener refuses before it sends them, as over
// CIReceiptStoredBudget.
func WithCIReceiptsRefused(counter *metrics.FixedCounter) GitHubOption {
	return func(o *githubOptions) { o.ciReceiptsRefused = counter }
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
