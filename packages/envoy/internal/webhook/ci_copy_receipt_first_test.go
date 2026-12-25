package webhook

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	receiptFirstCopies   = "ENVOY_CI_COPIES"
	receiptFirstReceipts = "ENVOY_CI_RECEIPTS"
)

type steppedStoredPublisher struct {
	*bus.Client
	refuse   func(stream string, attempt int) bool
	before   func(stream string, attempt int)
	attempts map[string]int
	stored   []string
}

func (p *steppedStoredPublisher) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream, key string, observed func(string, bool, bool, int)) (uint64, error) {
	if p.attempts == nil {
		p.attempts = map[string]int{}
	}
	p.attempts[stream]++
	attempt := p.attempts[stream]
	if p.refuse != nil && p.refuse(stream, attempt) {
		return 0, errors.New(stream + " refuses the publish")
	}
	if p.before != nil {
		p.before(stream, attempt)
	}
	seq, err := p.Client.PublishStoredEachWithin(ctx, item, stream, key, observed)
	if err == nil {
		p.stored = append(p.stored, stream)
	}
	return seq, err
}

func receiptFirstHandler(publisher Publisher, epoch func() int64) http.Handler {
	return GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithCICopies(true, epoch, nil), WithCILane(nil, nil), WithCISessionFollowers(nil))
}

type storedReceipt struct {
	contracts.GitHubCIReceipt
	msg *nats.RawStreamMsg
}

func (r *ciLaneRig) receiptsOf(t *testing.T, delivery string) []storedReceipt {
	t.Helper()
	var held []storedReceipt
	for _, msg := range r.streamMessages(t, receiptFirstReceipts) {
		receipt, err := contracts.DecodeGitHubCIReceipt(msg.Subject, envelopeOf(t, msg))
		if err != nil {
			t.Fatalf("decode receipt %d: %v", msg.Sequence, err)
		}
		if receipt.DeliveryGUID == delivery {
			held = append(held, storedReceipt{receipt, msg})
		}
	}
	return held
}

func (r *ciLaneRig) copiesOf(t *testing.T, delivery string) []*nats.RawStreamMsg {
	t.Helper()
	var held []*nats.RawStreamMsg
	for _, msg := range r.streamMessages(t, receiptFirstCopies) {
		if envelopeOf(t, msg).SourceEventID == delivery {
			held = append(held, msg)
		}
	}
	return held
}

func (r *ciLaneRig) anotherListenersCopy(t *testing.T) {
	t.Helper()
	if _, err := r.js.Publish("envoy.ci.copies.another-listener.repo.workflow_job.completed", []byte(`{}`)); err != nil {
		t.Fatalf("store another listener's copy: %v", err)
	}
}

func lastNames(receipts []storedReceipt, copy *nats.RawStreamMsg, epoch int64) bool {
	last := receipts[len(receipts)-1]
	for _, receipt := range receipts {
		if !receipt.ReceiptFirst {
			return false
		}
	}
	return len(receipts) >= 2 && receipts[0].Provisional && !last.Provisional &&
		last.RawStream == receiptFirstCopies && last.RawSequence == copy.Sequence && last.RawEpoch == epoch
}

// The listener stores a delivery's receipt before its copy, so no copy is ever stored without a
// receipt that Dispatch's receipt coverage can count. A copy publish that fails after the receipt
// leaves the receipt naming the copy stream and its epoch and no copy, and answers 503 so GitHub
// redelivers. Each attempt stores a receipt of its own before its copy, never a repeat of an
// earlier attempt's, which may be days older than the copy and leave the stream before it does:
// the redelivery stores a fresh provisional receipt, then the copy, once, under its message id, then
// an exact receipt naming it. A later delivery of it does the same, finds the copy already stored,
// and its exact receipt names that copy, so the delivery's latest receipt always names its copy.
// Mutants: the copy published before the receipt (no receipt after the failed copy; fails); an
// earlier attempt's receipt repeated (the redelivery stores no receipt before its copy; fails); no
// exact receipt after the copy (fails).
func TestACopyThatFailsAfterItsReceiptIsStoredOnceByTheRedelivery(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	refuseCopies := true
	publisher := &steppedStoredPublisher{Client: rig.client, refuse: func(stream string, _ int) bool { return refuseCopies && stream == receiptFirstCopies }}
	handler := receiptFirstHandler(publisher, func() int64 { return epoch })
	delivery, body := uuid.NewString(), recordedJob(t, "completed")
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusServiceUnavailable {
		t.Fatalf("a failed copy publish answered HTTP %d, want 503: %s", result.Code, result.Body.String())
	}
	receipts := rig.receiptsOf(t, delivery)
	if len(receipts) != 1 || receipts[0].RawStream != receiptFirstCopies || receipts[0].RawEpoch != epoch || receipts[0].RawSequence == 0 {
		t.Fatalf("after the failed copy the receipt stream holds %+v of %s, want one receipt naming %s epoch %d", receipts, delivery, receiptFirstCopies, epoch)
	}
	if copies := rig.copiesOf(t, delivery); len(copies) != 0 {
		t.Fatalf("the failed copy publish left %d copies, want none", len(copies))
	}
	refuseCopies = false
	for attempt := range 3 {
		publisher.stored = nil
		before := len(rig.receiptsOf(t, delivery))
		if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
			t.Fatalf("delivery %d after the failure answered HTTP %d, want 200: %s", attempt+1, result.Code, result.Body.String())
		}
		copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
		if len(publisher.stored) == 0 || publisher.stored[0] != receiptFirstReceipts || len(receipts) == before {
			t.Fatalf("delivery %d after the failure stored %v and left %d receipts of %d, want a fresh receipt first", attempt+1, publisher.stored, len(receipts), before)
		}
		if len(copies) != 1 || !lastNames(receipts, copies[0], epoch) {
			t.Fatalf("delivery %d after the failure left %d copies and receipts %+v, want one copy and the latest receipt naming it", attempt+1, len(copies), receipts)
		}
	}
}

// A receipt that the stream does not store leaves no copy: the listener answers 503 and publishes
// nothing to the copy stream. GitHub's redelivery then stores a provisional receipt, the copy, and
// an exact receipt naming it.
// Mutants: the copy published before the receipt (one copy with no receipt; fails); no exact
// receipt after a copy that landed where the provisional one said (fails).
func TestAReceiptThatIsNotStoredStoresNoCopy(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	refuseReceipts := true
	publisher := &steppedStoredPublisher{Client: rig.client, refuse: func(stream string, _ int) bool { return refuseReceipts && stream == receiptFirstReceipts }}
	handler := receiptFirstHandler(publisher, func() int64 { return epoch })
	delivery, body := uuid.NewString(), recordedJob(t, "completed")
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusServiceUnavailable {
		t.Fatalf("a failed receipt publish answered HTTP %d, want 503: %s", result.Code, result.Body.String())
	}
	if copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery); len(copies) != 0 || len(receipts) != 0 {
		t.Fatalf("a failed receipt publish left %d copies and %d receipts, want none", len(copies), len(receipts))
	}
	refuseReceipts, publisher.stored = false, nil
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("the redelivery answered HTTP %d: %s", result.Code, result.Body.String())
	}
	if want := []string{receiptFirstReceipts, receiptFirstCopies, receiptFirstReceipts}; !slices.Equal(publisher.stored, want) {
		t.Fatalf("the redelivery stored %v, want %v", publisher.stored, want)
	}
	copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
	if len(copies) != 1 || len(receipts) != 2 || !lastNames(receipts, copies[0], epoch) {
		t.Fatalf("the redelivery stored %d copies and receipts %+v, want one copy, a provisional receipt and an exact one naming it", len(copies), receipts)
	}
}

// A provisional receipt is stored before its copy, so it names the sequence the listener expects the
// copy to take. When another listener's copy takes that sequence between the receipt and the copy,
// the copy lands later; either way the listener then stores an exact receipt naming the copy's own
// sequence, which Dispatch keeps in place of the provisional one.
// Mutants: the copy published before the receipt (one receipt, stored after the copy; fails); no
// exact receipt after the copy (the only receipt is provisional; fails).
func TestAReceiptThatExpectedAnotherSequenceIsFollowedByOneNamingTheCopy(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	publisher := &steppedStoredPublisher{Client: rig.client}
	handler := receiptFirstHandler(publisher, func() int64 { return epoch })
	first, body := uuid.NewString(), recordedJob(t, "completed")
	if result := serveSigned(handler, "workflow_job", first, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", result.Code, result.Body.String())
	}
	if copies, receipts := rig.copiesOf(t, first), rig.receiptsOf(t, first); len(copies) != 1 || len(receipts) != 2 || !lastNames(receipts, copies[0], epoch) ||
		receipts[0].RawSequence != copies[0].Sequence {
		t.Fatalf("the first delivery stored %d copies and receipts %+v, want a provisional and an exact receipt both naming the copy", len(copies), receipts)
	}
	publisher.stored = nil
	publisher.before = func(stream string, attempt int) {
		if stream == receiptFirstCopies && attempt == 2 {
			rig.anotherListenersCopy(t)
		}
	}
	second := uuid.NewString()
	if result := serveSigned(handler, "workflow_job", second, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", result.Code, result.Body.String())
	}
	if want := []string{receiptFirstReceipts, receiptFirstCopies, receiptFirstReceipts}; !slices.Equal(publisher.stored, want) {
		t.Fatalf("the second delivery stored %v, want %v", publisher.stored, want)
	}
	copies, receipts := rig.copiesOf(t, second), rig.receiptsOf(t, second)
	if len(copies) != 1 || len(receipts) != 2 {
		t.Fatalf("the second delivery stored %d copies and %d receipts, want one copy and two receipts", len(copies), len(receipts))
	}
	if receipts[0].RawSequence >= copies[0].Sequence || !lastNames(receipts, copies[0], epoch) {
		t.Errorf("the receipts name copies %d and %d, want one before the copy %d and then the copy itself", receipts[0].RawSequence, receipts[1].RawSequence, copies[0].Sequence)
	}
}

// A second receipt that the stream does not store answers 503, though the copy is stored, so GitHub
// redelivers; the redelivery stores the second receipt and answers 200.
// Mutant: the second receipt's failure ignored (HTTP 200 with no receipt naming the copy; fails).
func TestASecondReceiptThatIsNotStoredIsAnswered503(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	refuseSecond := true
	publisher := &steppedStoredPublisher{Client: rig.client, refuse: func(stream string, attempt int) bool {
		return refuseSecond && stream == receiptFirstReceipts && attempt == 2
	}, before: func(stream string, attempt int) {
		if stream == receiptFirstCopies && attempt == 1 {
			rig.anotherListenersCopy(t)
		}
	}}
	handler := receiptFirstHandler(publisher, func() int64 { return epoch })
	delivery, body := uuid.NewString(), recordedJob(t, "completed")
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusServiceUnavailable {
		t.Fatalf("a failed second receipt answered HTTP %d, want 503: %s", result.Code, result.Body.String())
	}
	copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
	if len(copies) != 1 || len(receipts) != 1 || receipts[0].RawSequence >= copies[0].Sequence {
		t.Fatalf("after the failed second receipt the streams hold %d copies and receipts %+v, want one copy and the receipt before it", len(copies), receipts)
	}
	refuseSecond = false
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("the redelivery answered HTTP %d: %s", result.Code, result.Body.String())
	}
	copies, receipts = rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
	if len(copies) != 1 || len(receipts) < 2 || !lastNames(receipts, copies[0], epoch) {
		t.Fatalf("the redelivery left %d copies and receipts %+v, want the one copy and a receipt naming it", len(copies), receipts)
	}
}

// A copy stream replaced between two deliveries of one delivery gets a receipt of its own: a
// receipt's message id names the copy stream's incarnation, so a redelivery's receipts are not taken
// for repeats of the receipts that named the replaced stream at the same sequence.
// Mutant: receipt message ids that name only the delivery and the copy's sequence (the redelivery
// stores no receipt naming the replacement; fails).
func TestARedeliveryToAReplacedCopyStreamStoresAReceiptNamingIt(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	refuseCopies := true
	publisher := &steppedStoredPublisher{Client: rig.client, refuse: func(stream string, _ int) bool { return refuseCopies && stream == receiptFirstCopies }}
	handler := receiptFirstHandler(publisher, func() int64 { return epoch })
	delivery, body := uuid.NewString(), recordedJob(t, "completed")
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusServiceUnavailable {
		t.Fatalf("a failed copy publish answered HTTP %d: %s", result.Code, result.Body.String())
	}
	refuseCopies = false
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("the redelivery answered HTTP %d: %s", result.Code, result.Body.String())
	}
	if copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery); len(copies) != 1 || len(receipts) != 3 || !lastNames(receipts, copies[0], epoch) {
		t.Fatalf("before the replacement the streams hold %d copies and receipts %+v, want one copy and the redelivery's exact receipt naming it", len(copies), receipts)
	}
	if err := rig.js.DeleteStream(receiptFirstCopies); err != nil {
		t.Fatal(err)
	}
	replaced := addCopyStream(t, rig.js, 12*time.Hour)
	if replaced == epoch {
		t.Fatalf("the replacement copy stream kept the epoch %d", epoch)
	}
	epoch = replaced
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("the delivery to the replacement answered HTTP %d: %s", result.Code, result.Body.String())
	}
	copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
	if len(copies) != 1 || !lastNames(receipts, copies[0], replaced) {
		t.Fatalf("the replacement holds %d copies and the receipts are %+v, want the last naming copy %d of epoch %d", len(copies), receipts, copies[0].Sequence, replaced)
	}
}

// A receipt names a copy sequence past every copy the stream held when the listener took the
// delivery: the listener reads the stream's last sequence before it stores the receipt, so a GitHub
// read whose boundary Dispatch already holds at or past that sequence was made after the delivery,
// and a copy stored by another listener does not make the receipt name an older sequence.
// Mutant: the expected sequence taken from this listener's own last copy (the receipt names copy 1,
// which another listener's copy holds; fails).
func TestAReceiptNamesNoCopyTheStreamHeldBeforeTheDelivery(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	rig.anotherListenersCopy(t)
	rig.anotherListenersCopy(t)
	handler := receiptFirstHandler(&steppedStoredPublisher{Client: rig.client}, func() int64 { return epoch })
	delivery := uuid.NewString()
	if result := serveSigned(handler, "workflow_job", delivery, recordedJob(t, "completed"), "", ""); result.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", result.Code, result.Body.String())
	}
	copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
	if len(copies) != 1 || len(receipts) != 2 || receipts[0].RawSequence != 3 || !lastNames(receipts, copies[0], epoch) {
		t.Fatalf("after two other copies the delivery stored %d copies and receipts %+v, want a provisional receipt naming copy 3 and an exact one", len(copies), receipts)
	}
}

// A copy stream whose identity no longer matches the one the listener holds stores nothing: the
// listener refreshes the identity and answers 503, so the redelivery names the stream it writes to.
// Mutant: the held identity trusted (a receipt names the replaced stream; fails).
func TestADeliveryToACopyStreamOfAnotherIdentityStoresNothing(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	held := addCopyStream(t, rig.js, 12*time.Hour)
	if err := rig.js.DeleteStream(receiptFirstCopies); err != nil {
		t.Fatal(err)
	}
	actual := addCopyStream(t, rig.js, 12*time.Hour)
	refreshes := 0
	handler := GitHubHandler("s", "@legion", "", rig.client, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithCICopies(true, func() int64 { return held }, func(context.Context) { refreshes++; held = actual }), WithCILane(nil, nil), WithCISessionFollowers(nil))
	delivery, body := uuid.NewString(), recordedJob(t, "completed")
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusServiceUnavailable || refreshes != 1 {
		t.Fatalf("a stale copy stream identity answered HTTP %d after %d refreshes, want 503 after one: %s", result.Code, refreshes, result.Body.String())
	}
	if copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery); len(copies) != 0 || len(receipts) != 0 {
		t.Fatalf("a stale copy stream identity stored %d copies and %d receipts, want none", len(copies), len(receipts))
	}
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("the redelivery answered HTTP %d: %s", result.Code, result.Body.String())
	}
	copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
	if len(copies) != 1 || len(receipts) != 2 || !lastNames(receipts, copies[0], actual) {
		t.Fatalf("the redelivery stored %d copies and receipts %+v, want a provisional and an exact receipt naming copy %d of epoch %d", len(copies), receipts, copies[0].Sequence, actual)
	}
}

// A copy stream replaced after the receipt and before the copy cannot leave a copy that no receipt
// of its stream names: the listener reads the stream's identity again after the copy, refreshes it
// and answers 503 when it changed, and the redelivery stores a receipt naming the replacement.
// Mutant: no identity read after the copy (HTTP 200 with only a receipt naming the replaced stream;
// fails).
func TestACopyStreamReplacedBetweenTheReceiptAndTheCopyIsAnswered503(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	original := epoch
	refreshes := 0
	publisher := &steppedStoredPublisher{Client: rig.client, before: func(stream string, attempt int) {
		if stream == receiptFirstCopies && attempt == 1 {
			if err := rig.js.DeleteStream(receiptFirstCopies); err != nil {
				t.Fatal(err)
			}
			addCopyStream(t, rig.js, 12*time.Hour)
		}
	}}
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithCICopies(true, func() int64 { return epoch }, func(ctx context.Context) {
			refreshes++
			if state, err := rig.client.CIStreamInfo(ctx, receiptFirstCopies); err == nil {
				epoch = state.Epoch
			}
		}), WithCILane(nil, nil), WithCISessionFollowers(nil))
	delivery, body := uuid.NewString(), recordedJob(t, "completed")
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusServiceUnavailable || refreshes != 1 || epoch == original {
		t.Fatalf("a copy stream replaced between the receipt and the copy answered HTTP %d after %d refreshes (identity %d, was %d), want 503 after one refresh: %s",
			result.Code, refreshes, epoch, original, result.Body.String())
	}
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("the redelivery answered HTTP %d: %s", result.Code, result.Body.String())
	}
	copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
	if len(copies) != 1 || len(receipts) == 0 || !lastNames(receipts, copies[0], epoch) {
		t.Fatalf("the redelivery left %d copies and receipts %+v, want the last naming copy %d of the replacement %d", len(copies), receipts, copies[0].Sequence, epoch)
	}
}
