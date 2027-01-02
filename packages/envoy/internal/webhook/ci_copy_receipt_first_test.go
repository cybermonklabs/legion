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
	after    func(stream string, attempt int)
	attempts map[string]int
	stored   []string
}

func (p *steppedStoredPublisher) step(stream string) error {
	if p.attempts == nil {
		p.attempts = map[string]int{}
	}
	p.attempts[stream]++
	attempt := p.attempts[stream]
	if p.refuse != nil && p.refuse(stream, attempt) {
		return errors.New(stream + " refuses the publish")
	}
	if p.before != nil {
		p.before(stream, attempt)
	}
	return nil
}

func (p *steppedStoredPublisher) publishStepped(stream string, publish func() (uint64, error)) (uint64, error) {
	if err := p.step(stream); err != nil {
		return 0, err
	}
	seq, err := publish()
	if err == nil {
		p.stored = append(p.stored, stream)
		if p.after != nil {
			p.after(stream, p.attempts[stream])
		}
	}
	return seq, err
}

func (p *steppedStoredPublisher) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream, key string, observed func(string, bool, bool, int)) (uint64, error) {
	return p.publishStepped(stream, func() (uint64, error) { return p.Client.PublishStoredEachWithin(ctx, item, stream, key, observed) })
}

func (p *steppedStoredPublisher) PublishCICopyWithin(ctx context.Context, item contracts.Envelope, key string, epoch int64, observed func(string, bool, bool, int)) (uint64, error) {
	return p.publishStepped(receiptFirstCopies, func() (uint64, error) { return p.Client.PublishCICopyWithin(ctx, item, key, epoch, observed) })
}

func (p *steppedStoredPublisher) PublishStoredOnceWithin(ctx context.Context, item contracts.Envelope, stream string) (uint64, error) {
	return p.publishStepped(stream, func() (uint64, error) { return p.Client.PublishStoredOnceWithin(ctx, item, stream) })
}

func receiptFirstHandler(publisher Publisher, epoch func() int64) http.Handler {
	return GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithCICopies(true, epoch, func(context.Context) (int64, error) { return epoch(), nil }), WithCILane(nil, nil), WithCISessionFollowers(nil))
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

func receiptWithoutID(receipt storedReceipt) bool {
	return receipt.ReceiptFirst && receipt.RawStream == receiptFirstCopies && receipt.msg.Header.Get(nats.MsgIdHdr) == ""
}

func withoutIDNaming(receipts []storedReceipt, epoch int64) bool {
	if len(receipts) == 0 || !slices.ContainsFunc(receipts, receiptWithoutID) {
		return false
	}
	for _, receipt := range receipts {
		if !receiptWithoutID(receipt) {
			return false
		}
	}
	return receipts[len(receipts)-1].RawEpoch == epoch
}

// withdraws is true where withdrawal takes first back: a receipt marked withdrawn that names the first
// receipt's lower bound and epoch, after a first receipt that names no accepted copy.
func withdraws(first, withdrawal storedReceipt) bool {
	return !first.Withdrawn && !first.CopyAccepted && withdrawal.Withdrawn && withdrawal.ReceiptFirst && !withdrawal.CopyAccepted &&
		withdrawal.RawSequence == first.RawSequence && withdrawal.RawEpoch == first.RawEpoch && first.msg.Sequence < withdrawal.msg.Sequence
}

func bounds(receipts []storedReceipt, copy *nats.RawStreamMsg, epoch int64) bool {
	return withoutIDNaming(receipts, epoch) && slices.ContainsFunc(receipts, func(receipt storedReceipt) bool {
		return !receipt.CopyAccepted && receipt.RawEpoch == epoch && receipt.RawSequence <= copy.Sequence
	}) && slices.ContainsFunc(receipts, func(receipt storedReceipt) bool {
		return receipt.CopyAccepted && receipt.RawEpoch == epoch && receipt.RawSequence == copy.Sequence
	})
}

// The listener stores a receipt each time it takes a delivery, before the copy and with no
// Nats-Msg-Id, so the receipt stream remembers no id for it: a copy publish that fails after the
// receipt leaves the receipt, a withdrawal of it (the same lower bound and epoch, marked withdrawn:
// main stores no receipt there) and no copy, and answers 503 so the delivery is sent again. Each later
// attempt stores a receipt, the copy once, under its message id, and a second receipt marked
// copy_accepted that names the copy's sequence, both receipts with no id, and no withdrawal; the
// lowest receipt sequence of the delivery is a lower bound of its copy's sequence.
// Mutants: the copy published before the receipt (no receipt after the failed copy; fails); a
// receipt stored under a message id (fails); a third receipt for an accepted attempt (fails); the
// receipt naming the copy left out (fails); no withdrawal after the failed copy (fails).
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
	if len(receipts) != 2 || !withoutIDNaming(receipts, epoch) || receipts[0].RawSequence == 0 || !withdraws(receipts[0], receipts[1]) {
		t.Fatalf("after the failed copy the receipt stream holds %+v of %s, want a receipt with no message id naming epoch %d and its withdrawal", receipts, delivery, epoch)
	}
	if copies := rig.copiesOf(t, delivery); len(copies) != 0 {
		t.Fatalf("the failed copy publish left %d copies, want none", len(copies))
	}
	refuseCopies = false
	for attempt := range 3 {
		publisher.stored = nil
		if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
			t.Fatalf("delivery %d after the failure answered HTTP %d, want 200: %s", attempt+1, result.Code, result.Body.String())
		}
		if want := []string{receiptFirstReceipts, receiptFirstCopies, receiptFirstReceipts}; !slices.Equal(publisher.stored, want) {
			t.Fatalf("delivery %d after the failure stored %v, want %v", attempt+1, publisher.stored, want)
		}
		copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
		if len(copies) != 1 || len(receipts) != 2*(attempt+1)+2 || !bounds(receipts, copies[0], epoch) || receipts[0].RawSequence > copies[0].Sequence ||
			slices.ContainsFunc(receipts[2:], func(receipt storedReceipt) bool { return receipt.Withdrawn }) {
			t.Fatalf("delivery %d after the failure left %d copies and receipts %+v, want one copy, a receipt with no id and its withdrawal for the failed attempt and two for each later one, the first a lower bound of the copy", attempt+1, len(copies), receipts)
		}
	}
}

// The listener answers 200 only after the copy_accepted receipt is stored: a copy_accepted receipt
// that the receipt stream does not store answers 503, with the first receipt, its withdrawal and the
// copy stored (main stores no receipt there), and the redelivery stores a first receipt, the copy
// again as a duplicate, and the copy_accepted receipt that names it. Control: a handler that answers
// 200 without the copy_accepted receipt (fails at the first answer). Mutant: no withdrawal (fails).
func TestACopyAcceptedReceiptThatIsNotStoredAnswers503(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	refuseAccepted := true
	publisher := &steppedStoredPublisher{Client: rig.client, refuse: func(stream string, attempt int) bool {
		return refuseAccepted && stream == receiptFirstReceipts && attempt == 2
	}}
	handler := receiptFirstHandler(publisher, func() int64 { return epoch })
	delivery, body := uuid.NewString(), recordedJob(t, "completed")
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusServiceUnavailable {
		t.Fatalf("a copy_accepted receipt the stream did not store answered HTTP %d, want 503: %s", result.Code, result.Body.String())
	}
	copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
	if len(copies) != 1 || len(receipts) != 2 || receipts[0].CopyAccepted || !withoutIDNaming(receipts, epoch) ||
		receipts[0].RawSequence > copies[0].Sequence || !withdraws(receipts[0], receipts[1]) {
		t.Fatalf("the refused copy_accepted receipt left %d copies and receipts %+v, want the copy, its first receipt and that receipt's withdrawal", len(copies), receipts)
	}
	refuseAccepted, publisher.stored = false, nil
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("the redelivery answered HTTP %d: %s", result.Code, result.Body.String())
	}
	if want := []string{receiptFirstReceipts, receiptFirstCopies, receiptFirstReceipts}; !slices.Equal(publisher.stored, want) {
		t.Fatalf("the redelivery stored %v, want %v", publisher.stored, want)
	}
	copies, receipts = rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
	if len(copies) != 1 || len(receipts) != 4 || !bounds(receipts, copies[0], epoch) || receipts[3].Withdrawn {
		t.Fatalf("the redelivery left %d copies and receipts %+v, want one copy, two first receipts, a withdrawal of the first and one naming the copy", len(copies), receipts)
	}
}

// A receipt that the stream does not store leaves no copy: the listener answers 503 and publishes
// nothing to the copy stream. The redelivery stores a receipt, the copy and a receipt naming it.
// Mutants: the copy published before the receipt (one copy with no receipt; fails); no receipt
// naming the copy after it (fails).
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
	if len(copies) != 1 || len(receipts) != 2 || !bounds(receipts, copies[0], epoch) {
		t.Fatalf("the redelivery stored %d copies and receipts %+v, want one copy, a receipt with no id bounding it and one naming it", len(copies), receipts)
	}
}

// A receipt is stored before its copy, so it names the sequence after the copy stream's last as
// the listener read it. When another listener's copy takes that sequence between the receipt and the
// copy, the copy lands later and the receipt stays a lower bound of it; only the second receipt,
// stored after the copy and marked copy_accepted, names the copy's sequence.
// Mutants: the copy published before the receipt (fails); the first receipt naming the copy (fails).
func TestAReceiptBoundsACopyThatLandsLater(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	publisher := &steppedStoredPublisher{Client: rig.client, before: func(stream string, attempt int) {
		if stream == receiptFirstCopies && attempt == 1 {
			rig.anotherListenersCopy(t)
		}
	}}
	handler := receiptFirstHandler(publisher, func() int64 { return epoch })
	delivery := uuid.NewString()
	if result := serveSigned(handler, "workflow_job", delivery, recordedJob(t, "completed"), "", ""); result.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", result.Code, result.Body.String())
	}
	if want := []string{receiptFirstReceipts, receiptFirstCopies, receiptFirstReceipts}; !slices.Equal(publisher.stored, want) {
		t.Fatalf("the delivery stored %v, want %v", publisher.stored, want)
	}
	copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
	if len(copies) != 1 || len(receipts) != 2 || !bounds(receipts, copies[0], epoch) || receipts[0].RawSequence >= copies[0].Sequence {
		t.Fatalf("the delivery stored %d copies and receipts %+v, want a first receipt naming a sequence before the copy and a second naming the copy", len(copies), receipts)
	}
}

// A copy stream replaced between two deliveries of one delivery gets a receipt of its own, naming
// the replacement's identity and a lower bound of the copy there.
// Mutant: the stream identity read once and kept (the receipt names the replaced stream; fails).
func TestARedeliveryToAReplacedCopyStreamStoresAReceiptNamingIt(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	handler := receiptFirstHandler(&steppedStoredPublisher{Client: rig.client}, func() int64 { return epoch })
	delivery, body := uuid.NewString(), recordedJob(t, "completed")
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("the first delivery answered HTTP %d: %s", result.Code, result.Body.String())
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
	if len(copies) != 1 || len(receipts) != 4 || !bounds(receipts, copies[0], replaced) {
		t.Fatalf("the replacement holds %d copies and the receipts are %+v, want one bounding copy %d of epoch %d", len(copies), receipts, copies[0].Sequence, replaced)
	}
}

// A receipt names a copy sequence past every copy the stream held when the listener took the
// delivery: the listener reads the stream's last sequence before it stores the receipt, so a GitHub
// read whose boundary Dispatch holds at or past that sequence was made after the delivery.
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
	if len(copies) != 1 || len(receipts) != 2 || receipts[0].RawSequence != 3 || !bounds(receipts, copies[0], epoch) {
		t.Fatalf("after two other copies the delivery stored %d copies and receipts %+v, want a first receipt naming copy 3 and a second naming the copy", len(copies), receipts)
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
		WithCICopies(true, func() int64 { return held }, func(context.Context) (int64, error) {
			refreshes++
			held = actual
			return held, nil
		}), WithCILane(nil, nil), WithCISessionFollowers(nil))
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
	if len(copies) != 1 || len(receipts) != 2 || !bounds(receipts, copies[0], actual) {
		t.Fatalf("the redelivery stored %d copies and receipts %+v, want two receipts bounding copy %d of epoch %d", len(copies), receipts, copies[0].Sequence, actual)
	}
}

// The copy stream replaced between a copy's publish and its acknowledgement: the stream that took
// the copy is gone and the acknowledgement names its sequence. The publisher here replaces the stream
// once the old stream stored the copy and before the acknowledgement reaches the listener, which is
// what the listener sees when the replacement lands between the two. The listener reads the stream's
// epoch again after the acknowledgement, finds the replacement, and answers 503 with no copy_accepted
// receipt, so no receipt names a copy that the replacement does not hold and Dispatch's ledger gets no
// coverage from the attempt; it withdraws the first receipt, as main stores none. The redelivery
// stores a receipt, the copy and a copy_accepted receipt, each naming the replacement.
// Mutants: the epoch read after the acknowledgement dropped (the listener answers 200 and a
// copy_accepted receipt names the replaced stream's copy; fails); no withdrawal (fails).
func TestACopyStreamReplacedBetweenACopysPublishAndItsAckIsAnswered503(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	original, replace := epoch, true
	publisher := &steppedStoredPublisher{Client: rig.client, after: func(stream string, _ int) {
		if stream == receiptFirstCopies && replace {
			replace = false
			if err := rig.js.DeleteStream(receiptFirstCopies); err != nil {
				t.Fatal(err)
			}
			addCopyStream(t, rig.js, 12*time.Hour)
		}
	}}
	reads := 0
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithCICopies(true, func() int64 { return epoch }, func(ctx context.Context) (int64, error) {
			reads++
			state, err := rig.client.CIStreamInfo(ctx, receiptFirstCopies)
			if err == nil {
				epoch = state.Epoch
			}
			return state.Epoch, err
		}), WithCILane(nil, nil), WithCISessionFollowers(nil))
	delivery, body := uuid.NewString(), recordedJob(t, "completed")
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusServiceUnavailable || reads != 1 || epoch == original {
		t.Fatalf("a copy stream replaced between the copy's publish and its acknowledgement answered HTTP %d after %d epoch reads (identity %d, was %d), want 503 after one: %s",
			result.Code, reads, epoch, original, result.Body.String())
	}
	if receipts := rig.receiptsOf(t, delivery); len(receipts) != 2 || receipts[0].CopyAccepted || receipts[0].RawEpoch != original ||
		!withdraws(receipts[0], receipts[1]) {
		t.Fatalf("the attempt whose copy the replaced stream took left receipts %+v, want only its first receipt, naming the replaced stream %d, and that receipt's withdrawal", receipts, original)
	}
	if copies := rig.copiesOf(t, delivery); len(copies) != 0 {
		t.Fatalf("the replacement holds %d copies of a delivery whose copy the replaced stream took", len(copies))
	}
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("the redelivery answered HTTP %d: %s", result.Code, result.Body.String())
	}
	copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
	if len(copies) != 1 || len(receipts) != 4 || !bounds(receipts, copies[0], epoch) || receipts[0].RawEpoch != original || receipts[3].Withdrawn {
		t.Fatalf("the redelivery left %d copies and receipts %+v, want a receipt of the replaced stream %d, its withdrawal, and two bounding the copy in the replacement %d", len(copies), receipts, original, epoch)
	}
}

// The copy stream replaced between a delivery's first receipt and its copy's publish: the copy lands in
// the replacement, under the copy subjects it shares with the replaced stream, and the listener's epoch
// read after the acknowledgement finds the replacement and answers 503 with no copy_accepted receipt.
// The redelivery's copy is the one the replacement holds, and its copy_accepted receipt names that
// sequence. The refused attempt withdraws its first receipt, as main stores none. Named limit: until
// then the replacement holds that copy with no receipt of its own epoch, and the redelivery's first
// receipt names the sequence after it, so no first receipt of the replacement bounds it from below;
// only copy_accepted names it. At most one copy per delivery in flight across the replacement; the
// operator replaces the stream only with the CI lane suspended and its copy writers drained.
// Mutants: the epoch read after the acknowledgement dropped (the listener answers 200 and a
// copy_accepted receipt names the replaced stream with the replacement's sequence; fails); no
// withdrawal (fails).
func TestACopyStreamReplacedBetweenTheReceiptAndTheCopyIsAnswered503(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	original := epoch
	reads := 0
	publisher := &steppedStoredPublisher{Client: rig.client, before: func(stream string, attempt int) {
		if stream == receiptFirstCopies && attempt == 2 {
			if err := rig.js.DeleteStream(receiptFirstCopies); err != nil {
				t.Fatal(err)
			}
			addCopyStream(t, rig.js, 12*time.Hour)
		}
	}}
	handler := GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithCICopies(true, func() int64 { return epoch }, func(ctx context.Context) (int64, error) {
			reads++
			state, err := rig.client.CIStreamInfo(ctx, receiptFirstCopies)
			if err == nil {
				epoch = state.Epoch
			}
			return state.Epoch, err
		}), WithCILane(nil, nil), WithCISessionFollowers(nil))
	delivery, body := uuid.NewString(), recordedJob(t, "completed")
	if result := serveSigned(handler, "workflow_job", uuid.NewString(), body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("store a copy in the old stream: HTTP %d: %s", result.Code, result.Body)
	}
	reads = 0
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusServiceUnavailable || reads != 1 || epoch == original {
		t.Fatalf("a copy stream replaced between the receipt and the copy answered HTTP %d after %d epoch reads (identity %d, was %d), want 503 after one: %s",
			result.Code, reads, epoch, original, result.Body.String())
	}
	if receipts := rig.receiptsOf(t, delivery); len(receipts) != 2 || receipts[0].CopyAccepted || receipts[0].RawEpoch != original ||
		!withdraws(receipts[0], receipts[1]) {
		t.Fatalf("the attempt whose copy the replacement took left receipts %+v, want only its first receipt, naming the replaced stream %d, and that receipt's withdrawal", receipts, original)
	}
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("the redelivery answered HTTP %d: %s", result.Code, result.Body.String())
	}
	copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
	if len(copies) != 1 || len(receipts) != 4 || receipts[0].RawEpoch != original || !withdraws(receipts[0], receipts[1]) ||
		receipts[2].CopyAccepted || receipts[2].Withdrawn || receipts[2].RawEpoch != epoch || !receipts[3].CopyAccepted ||
		receipts[3].RawEpoch != epoch || receipts[3].RawSequence != copies[0].Sequence || receipts[2].RawSequence <= copies[0].Sequence {
		t.Fatalf("the redelivery left %d copies and receipts %+v, want a receipt of the replaced stream %d and its withdrawal, a first receipt of the replacement %d past its copy and a copy_accepted receipt naming the copy", len(copies), receipts, original, epoch)
	}
}

// A withdrawal that the receipt stream does not store leaves the first receipt standing: the answer is
// the copy's 503 either way, and Dispatch holds the first receipt until its hold ends by the minute
// rule or the 72 hours (ci_receipt_uncovered). This is the named limit of a stuck first receipt. The
// redelivery stores its own first receipt, the copy and the copy_accepted receipt.
// Control: the withdrawal stored (two receipts after the failed copy; the check of one fails).
func TestAWithdrawalThatIsNotStoredLeavesTheFirstReceipt(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	failing := true
	publisher := &steppedStoredPublisher{Client: rig.client, refuse: func(stream string, attempt int) bool {
		return failing && (stream == receiptFirstCopies || stream == receiptFirstReceipts && attempt == 2)
	}}
	handler := receiptFirstHandler(publisher, func() int64 { return epoch })
	delivery, body := uuid.NewString(), recordedJob(t, "completed")
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusServiceUnavailable {
		t.Fatalf("a failed copy whose withdrawal failed answered HTTP %d, want 503: %s", result.Code, result.Body.String())
	}
	if receipts := rig.receiptsOf(t, delivery); len(receipts) != 1 || receipts[0].Withdrawn || !withoutIDNaming(receipts, epoch) {
		t.Fatalf("a failed copy whose withdrawal failed left receipts %+v, want its first receipt alone", receipts)
	}
	if attempts := publisher.attempts[receiptFirstReceipts]; attempts != 2 {
		t.Fatalf("the failed copy made %d receipt publishes, want the first receipt and one withdrawal", attempts)
	}
	failing, publisher.stored = false, nil
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("the redelivery answered HTTP %d: %s", result.Code, result.Body.String())
	}
	copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
	if len(copies) != 1 || len(receipts) != 3 || !bounds(receipts, copies[0], epoch) ||
		slices.ContainsFunc(receipts, func(receipt storedReceipt) bool { return receipt.Withdrawn }) {
		t.Fatalf("the redelivery left %d copies and receipts %+v, want one copy, two first receipts and one naming the copy", len(copies), receipts)
	}
}

func TestCICopyKeepsTheBodyAtTheRelayLimit(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	body := recordedJob(t, "completed")
	copied := projectedCopy(t, "workflow_job", body)
	example := uuid.NewString()
	handler := receiptFirstHandler(rig.client, func() int64 { return epoch })
	if result := serveSigned(handler, "workflow_job", example, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("measure an uncapped copy: HTTP %d: %s", result.Code, result.Body)
	}
	copies := rig.copiesOf(t, example)
	if len(copies) != 1 || envelopeOf(t, copies[0]).Payload != copied {
		t.Fatalf("the uncapped delivery stored %d copies, want one with the copied fields", len(copies))
	}
	limit := len(copies[0].Data) + bus.RelayFrameHeaderBytes(copies[0].Subject)
	client, err := bus.Connect([]string{rig.client.Connection().ConnectedUrl()}, bus.WithMaxPayloadCap(int64(limit)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	delivery := uuid.NewString()
	handler = receiptFirstHandler(client, func() int64 { return epoch })
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("copy with payload limit %d: HTTP %d: %s", limit, result.Code, result.Body)
	}
	copies = rig.copiesOf(t, delivery)
	if len(copies) != 1 || envelopeOf(t, copies[0]).Payload != copied {
		t.Fatalf("at the relay's byte limit %d the delivery stored %d copies, want one with the copied fields", limit, len(copies))
	}
}
