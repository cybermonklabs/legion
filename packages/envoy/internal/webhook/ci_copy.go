package webhook

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
)

// WithCICopies enables the dedicated CI copy and receipt streams. epoch reads a
// cached stream identity; refresh is called when the copy publish fails or the
// copy stream answers another identity, read before the receipt and again after
// the copy.
// Each attempt at a delivery stores one receipt before the copy, with no
// Nats-Msg-Id, naming the sequence after the copy stream's last, which the
// listener reads first: a lower bound of the sequence the copy takes. The
// delivery is answered 200 only once the receipt and the copy are stored, and
// Dispatch's redelivery sweep asks GitHub again for a delivery answered 5xx.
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
	PublishStoredEachWithin(context.Context, contracts.Envelope, string, func(string) string, func(string, bool, bool, int)) (uint64, error)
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
	if !ok {
		failures.deliveryFailed(w, githubPublishAction, errors.New("CI copies require a stored publisher"), failedOn{input.Delivery, input.Event, item.Topic})
		return true, false
	}
	copyID := ciCopyID(secret, item.DedupeKey)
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
	sameStream := func() (bus.NotificationStreamState, bool) {
		stream, err := store.CIStreamInfo(ctx, cievidence.CopiesStream)
		if err == nil && stream.Epoch != epoch {
			if o.refreshCICopyEpoch != nil {
				o.refreshCICopyEpoch(ctx)
			}
			err = fmt.Errorf("the CI copy stream answers identity %d, not %d", stream.Epoch, epoch)
		}
		if err != nil {
			failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, item.Topic})
			return stream, false
		}
		return stream, true
	}
	stream, ok := sameStream()
	if !ok {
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
		if o.refreshCICopyEpoch != nil {
			o.refreshCICopyEpoch(ctx)
		}
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{input.Delivery, input.Event, item.Topic})
		return true, false
	}
	if _, ok := sameStream(); !ok {
		return true, false
	}
	referenceID, receiptID := ciNotificationID(secret, item.DedupeKey), ciNotificationID(secret, contracts.GitHubCIReceiptDedupeKey(input.Delivery))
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
		if _, err = store.PublishStoredEachWithin(ctx, reference, bus.Stream, referenceID, resultOnly); err != nil {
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

// ciWebhookMAC is the HMAC-SHA256 under the webhook's secret over input, which names a CI record.
func ciWebhookMAC(secret, input string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("envoy-ci-publish-id\x00" + input))
	return mac.Sum(nil)
}

// ciNotificationID gives the Nats-Msg-Id a CI reference or receipt of key takes on ENVOY_NOTIFICATIONS:
// ci-webhook., the hex HMAC of the key, a colon and the subject it is stored under, so the reference
// under a repository's former name (ghrename) takes an id of its own.
func ciNotificationID(secret, key string) func(string) string {
	stored := "ci-webhook." + hex.EncodeToString(ciWebhookMAC(secret, key))
	return func(subject string) string { return bus.ForwardMsgID(stored, subject) }
}

// ciCopyID gives the Nats-Msg-Id the copy of key takes on ENVOY_CI_COPIES: the first 128 bits of the
// same HMAC over the key and the subject, as 22 base64url characters. The stream keeps each id for
// its duplicate window, so the id's length sizes the hub's memory for that window. Only a holder of
// the secret can make the id, so a session cannot store a message under a copy's id first.
func ciCopyID(secret, key string) func(string) string {
	return func(subject string) string {
		return base64.RawURLEncoding.EncodeToString(ciWebhookMAC(secret, key+"\x00"+subject)[:16])
	}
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
