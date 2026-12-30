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
	"github.com/sjawhar/envoy/githubbody"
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
	// fields is true where the stored copy holds only the fields Dispatch reads, and followed where
	// the listener tells followers of copies. whole stores the copy as the listener stored it
	// before copies held only those fields, once in an attempt, and names it in a receipt.
	fields, followed bool
	whole            func(context.Context) (contracts.Envelope, error)
}

// ciCopyFieldsID sets the message ID of a copy that holds only the fields Dispatch reads apart
// from the ID of the whole body or its marker, which is the ID it had before. So a copy stored
// under the whole body's ID never holds only those fields, and a follower's whole body is never
// taken for a duplicate of them.
const ciCopyFieldsID = "\x00fields"

func (o githubOptions) storeCICopy(ctx context.Context, failures *failedDeliveries, publisher Publisher,
	input contracts.GithubEnvelopeInput, raw []byte, targetType, targetID, secret string,
	published func(key string) func(topic string, duplicate, resent bool), publishedResult func(duplicate, resent bool)) (*ciCopy, *refusal) {
	if !o.carriesCopy(input.Event, targetType, targetID) {
		return nil, nil
	}
	input.EventID, input.TraceID = id.New(), id.New()
	item, copied := contracts.GithubCICopy(input, raw)
	if !copied {
		return nil, nil
	}
	copyInput := input
	delivery := item
	item.Topic = contracts.GitHubCICopyReferenceStreamSubject(item.Topic)
	failed := func(err error, topic string) (*ciCopy, *refusal) {
		return nil, failures.logFailure(githubPublishAction, err, failedOn{input.Delivery, input.Event, topic})
	}
	// Dispatch reads only some fields of a delivery, and a session that follows it reads GitHub's
	// whole body. The listener's own registry view answers without a read whether such a follower
	// may be registered. Where it may, or where there is no view but there are followers to tell,
	// the copy is the whole body; otherwise it is the fields Dispatch reads. tellCIFollowers asks
	// the caught-up registry, and stores the whole body for a follower that the view missed.
	fields := o.ciFollowerView != nil && !o.ciFollowerView(delivery.Topic) || o.ciFollowerView == nil && o.ciSessionFollowers == nil
	if fields {
		projected, err := githubbody.ProjectCICopy(input.Event, raw)
		if err != nil {
			return failed(fmt.Errorf("project the CI copy: %w", err), item.Topic)
		}
		item.Payload = projected
	}
	store, ok := publisher.(storedCIPublisher)
	if !ok || o.readCICopyEpoch == nil {
		return failed(errors.New("CI copies require a stored publisher and a read of the copy stream's epoch"), item.Topic)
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
	// storeWhole stores the copy as the listener stored it before copies held only the fields:
	// GitHub's whole body, or its marker where the body is too large to publish.
	storeWhole := func(ctx context.Context) (uint64, error) {
		body := item
		body.Payload = string(raw)
		sequence, err := store.PublishStoredEachWithin(ctx, body, cievidence.CopiesStream, copyID, observe(sizes[0]))
		if errors.Is(err, bus.ErrTooLarge) && !errors.Is(err, bus.ErrUnacknowledged) {
			marker := contracts.GithubCICopyMarker(body, copyInput, len(raw), err.Error())
			sequence, err = store.PublishStoredEachWithin(ctx, marker, cievidence.CopiesStream, copyID, observe(sizes[1]))
		}
		return sequence, err
	}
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
	var sequence uint64
	if fields {
		fieldsID := ciWebhookStoreKey(secret, item.DedupeKey+ciCopyFieldsID)
		sequence, err = store.PublishStoredEachWithin(ctx, item, cievidence.CopiesStream, fieldsID, observe(sizes[0]))
		if (errors.Is(err, bus.ErrStreamFull) || errors.Is(err, bus.ErrTooLarge)) && !errors.Is(err, bus.ErrUnacknowledged) {
			// A whole body too large to publish is stored as its marker, and the marker can fit
			// a stream too full for the fields. So answer as the whole body's copy would: store
			// it, or its marker where it is too large, and answer 503 only where that is refused.
			fields = false
			sequence, err = storeWhole(ctx)
		}
	} else {
		sequence, err = storeWhole(ctx)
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
	var tried bool
	var wholeReceipt contracts.Envelope
	var wholeErr error
	whole := func(ctx context.Context) (contracts.Envelope, error) {
		if !tried {
			tried = true
			var sequence uint64
			if sequence, wholeErr = storeWhole(ctx); wholeErr == nil {
				wholeReceipt, wholeErr = contracts.GitHubCIReceiptForCopy(input, sequence, epoch)
			}
		}
		return wholeReceipt, wholeErr
	}
	return &ciCopy{store: store, delivery: delivery, receipt: receipt, copyID: copyID, receiptID: receiptID,
		fields: fields, followed: o.ciSessionFollowers != nil, whole: whole}, nil
}

// wholeOnFailure answers through w. Where the stored copy holds only the fields Dispatch reads, the
// listener tells followers of copies, and the answer is not a success, it first stores GitHub's
// whole body as the listener stored it before copies held only the fields. A redelivery of the delivery then finds that copy, as it found it
// before, so a follower that the registry names by then reads the whole body.
func (c *ciCopy) wholeOnFailure(ctx context.Context, w http.ResponseWriter) http.ResponseWriter {
	if c == nil || !c.fields || !c.followed {
		return w
	}
	return &ciWholeOnFailure{ResponseWriter: w, ctx: ctx, copied: c}
}

type ciWholeOnFailure struct {
	http.ResponseWriter
	ctx      context.Context
	copied   *ciCopy
	answered bool
}

func (w *ciWholeOnFailure) WriteHeader(status int) {
	if !w.answered && status >= http.StatusMultipleChoices {
		_, _ = w.copied.whole(w.ctx)
	}
	w.answered = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *ciWholeOnFailure) Write(b []byte) (int, error) {
	w.answered = true
	return w.ResponseWriter.Write(b)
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
	copied := stored.receipt
	if stored.fields {
		// The stored copy holds only the fields Dispatch reads, and the follower reads GitHub's
		// whole body. So store the whole body as the listener stored it before copies held only
		// the fields, under the message ID it had then, and refer the follower to it. That is a
		// write: the lookup above stays the one read for the delivery's followers.
		whole, err := stored.whole(ctx)
		switch {
		case err == nil:
			copied = whole
		case errors.Is(err, bus.ErrStreamFull) && !errors.Is(err, bus.ErrUnacknowledged):
			// Before copies held only the fields, a stream too full for the whole body refused the
			// copy: the listener answered 503, so GitHub was asked for a redelivery, and the
			// follower received nothing. Here the follower receives the fields, and the answer is
			// 200. An earlier attempt of the delivery that did not answer 200 stored the whole body
			// first (wholeOnFailure), so a redelivery refers the follower to the whole body where
			// the listener before did, unless that store failed as well.
		default:
			failures.deliveryFailed(w, githubPublishAction, err, failedOn{delivery, event, contracts.GitHubCICopyReferenceStreamSubject(stored.delivery.Topic)})
			return false
		}
	}
	reference := contracts.GitHubCICopyReference(stored.delivery, copied)
	if _, err = stored.store.PublishStoredEachWithin(ctx, reference, bus.Stream, stored.copyID, resultOnly(publishedResult)); err != nil {
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{delivery, event, reference.Topic})
		return false
	}
	if _, err = stored.store.PublishStoredEachWithin(ctx, stored.receipt, bus.Stream, stored.receiptID, resultOnly(publishedResult)); err != nil {
		failures.deliveryFailed(w, githubPublishAction, err, failedOn{delivery, event, stored.receipt.Topic})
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

// WithCIFollowerView names the listener's own view of the session registry: whether a registered
// ci follower may match a CI delivery's subject, answered without a read. The copy of a delivery it
// may match is GitHub's whole body, and of any other the fields Dispatch reads; where the caught-up
// registry then finds a follower, the listener stores the whole body for it as well. Without a
// view, a listener that tells followers stores the whole body.
func WithCIFollowerView(follows func(subject string) bool) GitHubOption {
	return func(o *githubOptions) { o.ciFollowerView = follows }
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
