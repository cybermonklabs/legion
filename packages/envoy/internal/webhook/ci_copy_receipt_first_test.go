package webhook

import (
	"context"
	"errors"
	"net/http"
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

type failingStoredPublisher struct {
	*bus.Client
	fail   string
	stored []string
}

func (p *failingStoredPublisher) PublishStoredEachWithin(ctx context.Context, item contracts.Envelope, stream, key string, observed func(string, bool, bool, int)) (uint64, error) {
	if stream == p.fail {
		return 0, errors.New(stream + " refuses the publish")
	}
	seq, err := p.Client.PublishStoredEachWithin(ctx, item, stream, key, observed)
	if err == nil {
		p.stored = append(p.stored, stream)
	}
	return seq, err
}

func receiptFirstHandler(publisher Publisher, epoch int64) http.Handler {
	return GitHubHandler("s", "@legion", "", publisher, &mockRecorder{}, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		WithCICopies(true, func() int64 { return epoch }, nil), WithCILane(nil, nil), WithCISessionFollowers(nil))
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

// The listener stores a delivery's receipt before its copy, so no copy is ever stored without a
// receipt that Dispatch's receipt coverage can count. A copy publish that fails after the receipt
// leaves the receipt naming the copy stream and its epoch and no copy, and answers 503 so GitHub
// redelivers. The redelivery stores the copy once, under its message id, and the last receipt of
// the delivery names that copy; a third delivery of it stores nothing new.
// Mutant: the copy published before the receipt (no receipt after the failed copy; fails).
func TestACopyThatFailsAfterItsReceiptIsStoredOnceByTheRedelivery(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	publisher := &failingStoredPublisher{Client: rig.client, fail: receiptFirstCopies}
	handler := receiptFirstHandler(publisher, epoch)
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
	publisher.fail = ""
	for attempt := range 2 {
		if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
			t.Fatalf("redelivery %d answered HTTP %d, want 200: %s", attempt+1, result.Code, result.Body.String())
		}
	}
	copies := rig.copiesOf(t, delivery)
	if len(copies) != 1 {
		t.Fatalf("the redeliveries stored %d copies, want one", len(copies))
	}
	receipts = rig.receiptsOf(t, delivery)
	if last := receipts[len(receipts)-1]; last.RawSequence != copies[0].Sequence || last.RawEpoch != epoch {
		t.Fatalf("the last receipt of %s names copy %d of epoch %d, want copy %d of epoch %d", delivery, last.RawSequence, last.RawEpoch, copies[0].Sequence, epoch)
	}
	for _, receipt := range receipts {
		if receipt.RawSequence > copies[0].Sequence {
			t.Errorf("receipt %d names copy %d, past the copy %d it was stored before", receipt.msg.Sequence, receipt.RawSequence, copies[0].Sequence)
		}
	}
	before := len(receipts)
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("a third delivery answered HTTP %d: %s", result.Code, result.Body.String())
	}
	if copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery); len(copies) != 1 || len(receipts) != before {
		t.Fatalf("a third delivery left %d copies and %d receipts, want 1 and %d", len(copies), len(receipts), before)
	}
}

// A receipt that the stream does not store leaves no copy: the listener answers 503 and publishes
// nothing to the copy stream. GitHub's redelivery then stores both, the receipt first.
// Mutant: the copy published before the receipt (one copy with no receipt; fails).
func TestAReceiptThatIsNotStoredStoresNoCopy(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	publisher := &failingStoredPublisher{Client: rig.client, fail: receiptFirstReceipts}
	handler := receiptFirstHandler(publisher, epoch)
	delivery, body := uuid.NewString(), recordedJob(t, "completed")
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusServiceUnavailable {
		t.Fatalf("a failed receipt publish answered HTTP %d, want 503: %s", result.Code, result.Body.String())
	}
	if copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery); len(copies) != 0 || len(receipts) != 0 {
		t.Fatalf("a failed receipt publish left %d copies and %d receipts, want none", len(copies), len(receipts))
	}
	publisher.fail, publisher.stored = "", nil
	if result := serveSigned(handler, "workflow_job", delivery, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("the redelivery answered HTTP %d: %s", result.Code, result.Body.String())
	}
	if len(publisher.stored) == 0 || publisher.stored[0] != receiptFirstReceipts {
		t.Fatalf("the redelivery stored %v, want the receipt first", publisher.stored)
	}
	copies, receipts := rig.copiesOf(t, delivery), rig.receiptsOf(t, delivery)
	if len(copies) != 1 || len(receipts) != 1 || receipts[0].RawSequence != copies[0].Sequence {
		t.Fatalf("the redelivery stored %d copies and receipts %+v, want one copy and one receipt naming it", len(copies), receipts)
	}
}

// A receipt is stored before its copy, so it names the copy's sequence as the listener expects it.
// When another copy takes that sequence first, the copy lands later and the listener stores a second
// receipt naming the copy's own sequence, which Dispatch keeps in place of the first; a copy that
// lands where the receipt said gets no second receipt.
// Mutants: the copy published before the receipt (one receipt, stored after the copy; fails); no
// second receipt where the copy landed elsewhere (the only receipt names another copy; fails).
func TestAReceiptThatExpectedAnotherSequenceIsFollowedByOneNamingTheCopy(t *testing.T) {
	t.Parallel()
	rig := newCILaneRig(t, nil)
	epoch := addCopyStream(t, rig.js, 12*time.Hour)
	handler := receiptFirstHandler(rig.client, epoch)
	first, body := uuid.NewString(), recordedJob(t, "completed")
	if result := serveSigned(handler, "workflow_job", first, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", result.Code, result.Body.String())
	}
	if copies, receipts := rig.copiesOf(t, first), rig.receiptsOf(t, first); len(copies) != 1 || len(receipts) != 1 || receipts[0].RawSequence != copies[0].Sequence {
		t.Fatalf("the first delivery stored %d copies and receipts %+v, want one receipt naming the copy", len(copies), receipts)
	}
	if _, err := rig.js.Publish("envoy.ci.copies.another-listener.repo.workflow_job.completed", []byte(`{}`)); err != nil {
		t.Fatalf("store another listener's copy: %v", err)
	}
	second := uuid.NewString()
	if result := serveSigned(handler, "workflow_job", second, body, "", ""); result.Code != http.StatusOK {
		t.Fatalf("HTTP %d: %s", result.Code, result.Body.String())
	}
	copies, receipts := rig.copiesOf(t, second), rig.receiptsOf(t, second)
	if len(copies) != 1 || len(receipts) != 2 {
		t.Fatalf("the second delivery stored %d copies and %d receipts, want one copy and two receipts", len(copies), len(receipts))
	}
	if !receipts[0].msg.Time.Before(copies[0].Time) {
		t.Errorf("the first receipt was stored at %s, not before the copy at %s", receipts[0].msg.Time, copies[0].Time)
	}
	if receipts[0].RawSequence >= copies[0].Sequence || receipts[1].RawSequence != copies[0].Sequence || receipts[1].RawEpoch != epoch {
		t.Errorf("the receipts name copies %d and %d, want one before the copy %d and then the copy itself", receipts[0].RawSequence, receipts[1].RawSequence, copies[0].Sequence)
	}
}
