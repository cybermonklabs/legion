package mergestate

import (
	"slices"
	"testing"
	"time"
)

func TestReviewClosedRetirementKeepsHeadSessionIdentityAcrossRestart(t *testing.T) {
	now := time.Unix(100, 0)
	listener, b, _ := newTestListener(staticSubscribers{})
	listener.Now = func() time.Time { return now }
	seedRetirementRecord(t, listener, b)
	observeRetirementClose(t, listener, false)
	now = now.Add(ClosedRetention)
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	r, kept := readRecord(t, b, testPR)
	if !kept || !slices.Contains(r.Delivered["h"], "s1") || !slices.Contains(r.Told, "h") {
		t.Fatalf("closed retirement forgot sent identity: kept=%t record=%+v", kept, r)
	}
	// A new listener on the same bucket has no in-memory receipt cache.
	restarted, _, publisher := newTestListener(staticSubscribers{testPR: {"s1"}})
	restarted.Bucket = b
	restarted.Now = listener.Now
	if _, err := restarted.headPushed("", restarted.now(), testPR, "main"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := update(b, testPR, false, func(r *Record) error {
		r.Apply(Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Conflicting, Seq: r.OwedSeq}, now)
		r.Apply(Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Conflicting, Seq: r.OwedSeq}, now.Add(ConfirmWait))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := restarted.Scan(); err != nil {
		t.Fatal(err)
	}
	if err := restarted.PublishPending(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(publisher.stored) != 0 {
		t.Fatalf("reopened head was told again after restart: %d copies", len(publisher.stored))
	}
}
