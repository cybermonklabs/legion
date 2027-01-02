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
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubbody"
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
// 200 only after three writes: the receipt, the copy, and, once the leader
// confirms that the copy's epoch still matches, the copy_accepted receipt. An
// attempt that stores the first receipt and then no copy_accepted receipt
// withdraws the first receipt before it answers the error.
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
	PublishCICopyWithin(context.Context, contracts.Envelope, string, int64, func(string, bool, bool, int)) (uint64, error)
	CIStreamInfoWithin(context.Context, string) (bus.NotificationStreamState, error)
}

type ciCopy struct {
	store             storedCIPublisher
	delivery, receipt contracts.Envelope
	copyID, receiptID string
}

type ciPublishIDs struct{ copyID, receiptID string }

func privateCIIDs(secret, delivery string) ciPublishIDs {
	return ciPublishIDs{
		copyID:    ciWebhookStoreKey(secret, contracts.GithubCICopyDedupeKey(delivery)),
		receiptID: ciWebhookStoreKey(secret, contracts.GitHubCIReceiptDedupeKey(delivery)),
	}
}

func (o githubOptions) storeCICopy(ctx context.Context, failures *failedDeliveries, publisher Publisher,
	input contracts.GithubEnvelopeInput, raw []byte, targetType, targetID, secret string, ids ciPublishIDs,
	published func(key string) func(topic string, duplicate, resent bool)) (*ciCopy, *refusal) {
	if !o.carriesCopy(input.Event, targetType, targetID) {
		return nil, nil
	}
	// A delivery that GitHub sends again keeps its event id, so that a host knows its message also where only the first
	// attempt stored the copy and only the second one its reference.
	if ids.copyID == "" {
		ids = privateCIIDs(secret, input.Delivery)
	}
	input.EventID, input.TraceID = id.Keyed(ids.copyID), id.New()
	item, copied := contracts.GithubCICopy(input, nil)
	if !copied {
		return nil, nil
	}
	failed := func(err error, topic string) (*ciCopy, *refusal) {
		return nil, failures.logFailure(githubPublishAction, err, failedOn{input.Delivery, input.Event, topic})
	}
	fields, projectErr := githubbody.ProjectCICopy(input.Event, raw)
	if projectErr != nil {
		return failed(fmt.Errorf("project the CI copy: %w", projectErr), item.Topic)
	}
	item.Payload = fields
	delivery := item
	item.Topic = contracts.GitHubCICopyReferenceStreamSubject(item.Topic)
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
	// So take the epoch before the first receipt and ask the stream's leader again
	// after the acknowledgement: a deleted stream never returns, so the same epoch
	// on both sides is the stream that took this sequence. Otherwise answer 503,
	// store no copy_accepted receipt, and let the redelivery copy the delivery again.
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
	stream, err := store.CIStreamInfoWithin(ctx, cievidence.CopiesStream)
	if err == nil && stream.Epoch != epoch {
		o.refreshAfterFailedCopy(ctx)
		err = fmt.Errorf("CI copy stream epoch changed from %d to %d before storing the receipt", epoch, stream.Epoch)
	}
	if err != nil {
		return failed(err, item.Topic)
	}
	firstSeq := stream.LastSeq + 1
	if refused := publishCIReceipt(ctx, failures, store, input, item, firstSeq, epoch, ciReceiptFirst); refused != nil {
		return nil, refused
	}
	// In each branch below that stores no copy_accepted receipt, main stores no receipt, so the
	// listener withdraws the first receipt.
	withdrawn := func(err error, topic string) (*ciCopy, *refusal) {
		withdrawFirstReceipt(ctx, failures, store, input, item, firstSeq, epoch)
		return failed(err, topic)
	}
	sequence, err := store.PublishCICopyWithin(ctx, item, ids.copyID, epoch, observe(sizes[0]))
	if errors.Is(err, bus.ErrTooLarge) && !errors.Is(err, bus.ErrUnacknowledged) {
		marker := contracts.GithubCICopyMarker(item, input, len(raw), err.Error())
		sequence, err = store.PublishCICopyWithin(ctx, marker, ids.copyID, epoch, observe(sizes[1]))
	}
	if err != nil {
		// A failed publish can follow a replacement, so read the epoch again.
		o.refreshAfterFailedCopy(ctx)
		return withdrawn(err, item.Topic)
	}
	if after, err := o.readCICopyEpoch(ctx); err != nil || after != epoch {
		if err == nil {
			err = fmt.Errorf("CI copy stream was replaced during the publish: epoch %d before it, %d after its acknowledgement", epoch, after)
		}
		return withdrawn(err, item.Topic)
	}
	if refused := publishCIReceipt(ctx, failures, store, input, item, sequence, epoch, ciReceiptAccepted); refused != nil {
		withdrawFirstReceipt(ctx, failures, store, input, item, firstSeq, epoch)
		return nil, refused
	}
	input.EventID, input.TraceID = id.New(), id.New()
	receipt, err := contracts.GitHubCIReceiptForCopy(input, sequence, epoch)
	if err != nil {
		return failed(err, item.Topic)
	}
	return &ciCopy{store: store, delivery: delivery, receipt: receipt, copyID: ids.copyID, receiptID: ids.receiptID}, nil
}

func resultOnly(publishedResult func(duplicate, resent bool)) func(string, bool, bool, int) {
	return func(_ string, duplicate, resent bool, _ int) { publishedResult(duplicate, resent) }
}

func (o githubOptions) tellCIFollowers(ctx context.Context, w http.ResponseWriter, failures *failedDeliveries, stored *ciCopy,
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

// ciReceiptMark is the mark of a receipt the listener stores in ENVOY_CI_RECEIPTS.
type ciReceiptMark int

const (
	ciReceiptFirst ciReceiptMark = iota
	ciReceiptAccepted
	ciReceiptWithdrawn
)

func publishCIReceipt(ctx context.Context, failures *failedDeliveries, store storedCIPublisher,
	input contracts.GithubEnvelopeInput, item contracts.Envelope, sequence uint64, epoch int64, mark ciReceiptMark) *refusal {
	input.EventID, input.TraceID = id.New(), id.New()
	build := contracts.GitHubCIReceiptFirstForCopy
	switch mark {
	case ciReceiptAccepted:
		build = contracts.GitHubCIAcceptedCopy
	case ciReceiptWithdrawn:
		build = contracts.GitHubCIReceiptWithdrawn
	}
	receipt, err := build(input, sequence, epoch)
	if err != nil {
		return failures.logFailure(githubPublishAction, err, failedOn{input.Delivery, input.Event, item.Topic})
	}
	dispatchReceipt := contracts.GitHubCIReceiptForDispatch(item, receipt)
	if _, err := store.PublishStoredOnceWithin(ctx, dispatchReceipt, cievidence.ReceiptsStream); err != nil {
		return failures.logFailure(githubPublishAction, err, failedOn{input.Delivery, input.Event, dispatchReceipt.Topic})
	}
	return nil
}

// ciReceiptWithdrawWait bounds the withdrawal's publish. It starts after a step that may have used up
// the stores' deadline, so it has a deadline of its own inside githubRecordReserve.
const ciReceiptWithdrawWait = time.Second

// withdrawFirstReceipt stores the withdrawal of the attempt's first receipt, which named firstSeq in
// the copy stream of epoch. A withdrawal that is not stored leaves the first receipt to the other ends
// of its hold (ci_receipt_uncovered); the delivery is answered with the error either way.
func withdrawFirstReceipt(ctx context.Context, failures *failedDeliveries, store storedCIPublisher,
	input contracts.GithubEnvelopeInput, item contracts.Envelope, firstSeq uint64, epoch int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ciReceiptWithdrawWait)
	defer cancel()
	_ = publishCIReceipt(ctx, failures, store, input, item, firstSeq, epoch, ciReceiptWithdrawn)
}

// refreshAfterFailedCopy reads the copy stream's epoch after a publish failure
// or a pre-publish epoch mismatch. The 503 waits for the read within the stores'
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
