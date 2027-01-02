package mergestate

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestReviewDepartureBeforeFirstScanStopsRetries(t *testing.T) {
	now := time.Unix(100, 0)
	listener, bucket, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	listener.Now = func() time.Time { return now }
	if err := observeReviewJSON(listener, "pull_request", `{"action":"synchronize","repository":{"owner":{"login":"cybermonklabs"},"name":"legion"},"pull_request":{"state":"open","number":6058,"base":{"ref":"main"},"head":{"sha":"h"}}}`); err != nil {
		t.Fatal(err)
	}
	r, _ := readRecord(t, bucket, testPR)
	if !r.Owed || r.OwedSeq == 0 {
		t.Fatalf("probe recorded no head trigger: %+v", r)
	}
	r.Apply(Answer{State: "OPEN", Head: "h", Base: "main", Mergeable: Unknown, Seq: r.OwedSeq}, now)
	if r.Due(now.Add(3 * ScanInterval)) {
		t.Fatalf("head-triggered read has no interest expiry before its first scan: %+v", r)
	}
}

func TestReviewBaseTriggerRenewsReadInterest(t *testing.T) {
	now := time.Unix(100, 0)
	listener, bucket, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	listener.Now = func() time.Time { return now }
	_, _, err := update(bucket, testPR, true, func(r *Record) error { r.Base = "main"; r.InterestUntil = ms(now.Add(-time.Second)); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := observeReviewJSON(listener, "push", `{"ref":"refs/heads/main","repository":{"owner":{"login":"cybermonklabs"},"name":"legion"}}`); err != nil {
		t.Fatal(err)
	}
	if err := listener.WorkPushes(t.Context()); err != nil {
		t.Fatal(err)
	}
	r, _ := readRecord(t, bucket, testPR)
	if !r.Owed || r.OwedSeq == 0 {
		t.Fatalf("probe recorded no base trigger: %+v", r)
	}
	if !r.Due(now) {
		t.Fatalf("fresh subscribed base trigger kept the expired lease: %+v", r)
	}
}

func observeReviewJSON(listener *Listener, kind, body string) error {
	var value map[string]any
	if err := json.Unmarshal([]byte(body), &value); err != nil {
		return err
	}
	return listener.Observe(context.Background(), "", kind, value)
}
