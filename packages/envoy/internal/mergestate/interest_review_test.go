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
	if r.Due(now, true) || r.Due(now.Add(3*ScanInterval), true) {
		t.Fatalf("a head-triggered read started before its first scan: %+v", r)
	}
}

// A base push owes a subscribed record a read and grants none: the read starts after the next scan
// writes the record's interest, also when the previous release's lease on it has expired.
func TestReviewBaseTriggerReadsAfterTheScan(t *testing.T) {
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
	r, _ := readRecord(t, bucket, testPR)
	if !r.Owed || r.OwedSeq == 0 {
		t.Fatalf("probe recorded no base trigger: %+v", r)
	}
	if r.Due(now, true) {
		t.Fatalf("a base webhook granted a read: %+v", r)
	}
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	r, _ = readRecord(t, bucket, testPR)
	if !r.Due(now, true) {
		t.Fatalf("the scan after a subscribed base trigger did not grant its read: %+v", r)
	}
}

func observeReviewJSON(listener *Listener, kind, body string) error {
	var value map[string]any
	if err := json.Unmarshal([]byte(body), &value); err != nil {
		return err
	}
	return listener.Observe(context.Background(), kind, value)
}
