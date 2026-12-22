package mergestate

import (
	"testing"

	"github.com/nats-io/nats.go"
)

func TestReplayReceivesActualCopyDespiteStaleConsumerCount(t *testing.T) {
	w := newWorld(t)
	followForReview(t, w, 1)
	for _, fixture := range []struct{ pr, head string }{{"B", "other"}, {"A", "head0"}} {
		if err := w.stream.Publish(Copy(pr(fixture.pr), Event{Head: fixture.head, Base: "main", ConfirmedAt: w.clock.UnixMilli()}, "s1")); err != nil {
			t.Fatal(err)
		}
	}
	w.stream.pendingSnapshot = func(info *nats.ConsumerInfo) { info.NumPending = 0 }
	if err := w.stream.receive("1", 1, "head0"); err != nil {
		t.Fatalf("stale consumer count hid the actual queued copy: %v", err)
	}
	if err := w.stream.receive("2", 1, "other"); err != nil {
		t.Fatalf("fetching the requested copy lost the other repository's copy: %v", err)
	}
	if w.stream.receipts[w.stream.receiptKey("1", 1, "head0")] != 1 || w.stream.receipts[w.stream.receiptKey("2", 1, "other")] != 1 {
		t.Fatalf("wrong actual receipt counts: %v", w.stream.receipts)
	}
}

func TestReplayDoesNotInventAMissingCopyFromOtherCopies(t *testing.T) {
	w := newWorld(t)
	followForReview(t, w, 1)
	if err := w.stream.Publish(Copy(pr("B"), Event{Head: "head0", Base: "main", ConfirmedAt: w.clock.UnixMilli()}, "s1")); err != nil {
		t.Fatal(err)
	}
	if err := w.stream.receive("1", 1, "head0"); err == nil {
		t.Fatal("a copy for PR 2 satisfied the missing receipt for PR 1")
	}
	if w.stream.receipts[w.stream.receiptKey("1", 1, "head0")] != 0 {
		t.Fatalf("invented a receipt for the dropped copy: %v", w.stream.receipts)
	}
	if err := w.stream.receive("2", 1, "head0"); err != nil {
		t.Fatalf("the actual unrelated copy was lost: %v", err)
	}
}

func TestReplayTransportExpiryDoesNotHideDuplicateReceipt(t *testing.T) {
	w := newWorld(t)
	followForReview(t, w, 1)
	env := Copy(pr("A"), Event{Head: "head0", Base: "main", ConfirmedAt: w.clock.UnixMilli()}, "s1")
	if err := w.stream.Publish(env); err != nil {
		t.Fatal(err)
	}
	if err := w.stream.receive("1", 1, "head0"); err != nil {
		t.Fatal(err)
	}
	if err := w.stream.expireRetiredTransport("1"); err != nil {
		t.Fatal(err)
	}
	if err := w.stream.Publish(env); err != nil {
		t.Fatal(err)
	}
	if err := w.stream.receive("1", 1, "head0"); err != nil {
		t.Fatal(err)
	}
	if got := w.stream.receipts[w.stream.receiptKey("1", 1, "head0")]; got != 2 {
		t.Fatalf("transport expiry hid a duplicate receipt: count %d, want 2; receipts %v", got, w.stream.receipts)
	}
}
