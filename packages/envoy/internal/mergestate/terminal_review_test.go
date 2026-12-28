package mergestate

import (
	"errors"
	"github.com/nats-io/nats.go"
	"testing"
	"time"
)

func TestReviewCloseWithoutSubscriberBlocksStaleStandingCopy(t *testing.T) {
	now := time.Unix(100, 0)
	listener, bucket, publisher := newTestListener(staticSubscribers{})
	listener.Now = func() time.Time { return now }
	_, _, err := update(bucket, testPR, true, func(r *Record) error { *r = confirmedRecord(now); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := observeReviewJSON(listener, "pull_request", `{"action":"closed","repository":{"owner":{"login":"cybermonklabs"},"name":"legion"},"pull_request":{"state":"closed","number":6058,"base":{"ref":"main"}}}`); err != nil {
		t.Fatal(err)
	}
	r, _ := readRecord(t, bucket, testPR)
	if !r.Owed || r.Due(now, true) {
		t.Fatalf("inactive close neither blocked the old copy nor suspended its read: %+v", r)
	}
	listener.Subscribers = staticSubscribers{testPR: {"s2"}}
	if err := listener.copyOne(testPR, []string{"s2"}); err != nil {
		t.Fatal(err)
	}
	if len(publisher.stored) != 0 {
		t.Fatal("S2 got the closed PR's stale conflict")
	}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	r, _ = readRecord(t, bucket, testPR)
	if !r.Due(now, true) {
		t.Fatalf("S2 did not renew terminal cleanup's read interest: %+v", r)
	}
	r.Apply(Answer{State: "CLOSED", Seq: r.OwedSeq}, now)
	if r.Standing != nil || r.Pending != nil || !r.Closed || len(r.Delivered["h"]) != 1 {
		t.Fatalf("terminal cleanup discarded history or retained a notice: %+v", r)
	}
}

func TestReviewInactiveUnknownClosedPRCreatesNoRecord(t *testing.T) {
	listener, bucket, _ := newTestListener(staticSubscribers{})
	if err := observeReviewJSON(listener, "pull_request", `{"action":"closed","repository":{"owner":{"login":"cybermonklabs"},"name":"legion"},"pull_request":{"state":"closed","number":6058,"base":{"ref":"main"}}}`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := bucket.Get(Key(testPR)); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("unsubscribed unknown PR created a record: %v", err)
	}
}
