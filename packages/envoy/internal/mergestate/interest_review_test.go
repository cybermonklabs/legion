package mergestate

import (
	"context"
	"encoding/json"
	"slices"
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
	if r.Due(now.Add(10 * time.Minute)) {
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
	return listener.Observe(context.Background(), kind, value)
}

type writeCountingBucket struct {
	mem    *memBucket
	now    func() time.Time
	writes map[string][]time.Time
}

func countWrites(l *Listener, mem *memBucket) *writeCountingBucket {
	b := &writeCountingBucket{mem: mem, now: l.now, writes: map[string][]time.Time{}}
	l.Bucket = b
	return b
}

func (b *writeCountingBucket) Get(key string) ([]byte, uint64, error) { return b.mem.Get(key) }

func (b *writeCountingBucket) Scan(ctx context.Context, filter string, visit func(string, []byte) error) error {
	return b.mem.Scan(ctx, filter, visit)
}

func (b *writeCountingBucket) Create(key string, value []byte) (uint64, error) {
	b.writes[key] = append(b.writes[key], b.now())
	return b.mem.Create(key, value)
}

func (b *writeCountingBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	b.writes[key] = append(b.writes[key], b.now())
	return b.mem.Update(key, value, last)
}

func (b *writeCountingBucket) Delete(key string, revision uint64) error {
	b.writes[key] = append(b.writes[key], b.now())
	return b.mem.Delete(key, revision)
}

func TestAQuietSubscribedRecordIsWrittenAtMostOncePerFiveMinutes(t *testing.T) {
	now := time.Unix(100, 0)
	listener, mem, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	listener.Now = func() time.Time { return now }
	bucket := countWrites(listener, mem)
	start := now
	for end := now.Add(time.Hour); now.Before(end); now = now.Add(ScanInterval) {
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		r, _ := readRecord(t, mem, testPR)
		if next := now.Add(ScanInterval); !r.Due(next) {
			t.Fatalf("the subscribed record's read lapses before the next scan, at %s: %+v", next.Sub(start), r)
		}
	}
	writes := bucket.writes[Key(testPR)]
	if len(writes) == 0 {
		t.Fatal("no scan wrote the record: the count saw nothing")
	}
	var at []string
	for i, w := range writes {
		at = append(at, w.Sub(start).String())
		if i > 0 && w.Sub(writes[i-1]) < 5*time.Minute {
			t.Fatalf("the scans wrote the quiet record %s apart; writes at %v", w.Sub(writes[i-1]), at)
		}
	}
	t.Logf("%d writes in an hour of scans, at %v", len(writes), at)
}

func TestADepartedSubscribersReadStopsAtTheNextScan(t *testing.T) {
	for _, p := range []PullRequest{testPR, {Owner: "acme", Repo: "site_io", Number: "1", TopicOnly: true}} {
		t.Run(Key(p), func(t *testing.T) {
			now := time.Unix(100, 0)
			subs := staticSubscribers{p: {"s1"}}
			listener, mem, _ := newTestListener(subs)
			listener.Now = func() time.Time { return now }
			bucket := countWrites(listener, mem)
			for end := now.Add(7 * time.Minute); now.Before(end); now = now.Add(ScanInterval) {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
			}
			if r, _ := readRecord(t, mem, p); !r.Due(now) {
				t.Fatalf("control: the read is not due as its last subscriber leaves: %+v", r)
			}
			delete(subs, p)
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			if r, kept := readRecord(t, mem, p); !kept || r.Due(now) {
				t.Fatalf("the read is still due, or the record is gone, at the first scan after its last subscriber left (kept %v): %+v", kept, r)
			}
			departed := len(bucket.writes[Key(p)])
			for end := now.Add(time.Hour); now.Before(end); {
				now = now.Add(ScanInterval)
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
			}
			later := len(bucket.writes[Key(p)]) - departed
			r, kept := readRecord(t, mem, p)
			if p.TopicOnly && (kept || later != 1) {
				t.Fatalf("an hour after departure the topic record is kept %v after %d more writes, want it deleted by one: %+v", kept, later, r)
			}
			if !p.TopicOnly && (!kept || later != 0) {
				t.Fatalf("an hour after departure the record is kept %v after %d more writes, want it kept with none: %+v", kept, later, r)
			}
		})
	}
}

func TestAScanCutsBackADeadlineMoreThanTenMinutesAhead(t *testing.T) {
	now := time.Unix(1000, 0)
	listener, mem, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	listener.Now = func() time.Time { return now }
	bucket := countWrites(listener, mem)
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	now = now.Add(-time.Minute)
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	r, _ := readRecord(t, mem, testPR)
	if n := len(bucket.writes[Key(testPR)]); n != 2 {
		t.Fatalf("after the clock moved back a minute the scans wrote %d times, want 2: %+v", n, r)
	}
	if ahead := time.UnixMilli(r.InterestUntil).Sub(now); ahead > 10*time.Minute {
		t.Fatalf("the stored deadline is %s ahead of the clock, more than 10 minutes", ahead)
	}
}

func TestANewSessionIsRecordedAtTheNextScan(t *testing.T) {
	for _, tc := range []struct {
		name     string
		standing bool
		restart  bool
	}{
		{"beside a standing conflict", true, false},
		{"with no standing conflict", false, false},
		{"after the listener restarts", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(100, 0)
			subs := staticSubscribers{testPR: {"s1"}}
			listener, mem, _ := newTestListener(subs)
			listener.Now = func() time.Time { return now }
			for range 2 {
				if err := listener.Scan(); err != nil {
					t.Fatal(err)
				}
				now = now.Add(ScanInterval)
			}
			if tc.standing {
				if _, _, err := update(mem, testPR, false, func(r *Record) error {
					r.Owed, r.Standing, r.Reached = false, &Event{Head: "h", Base: "main", ConfirmedAt: ms(now)}, []string{"s1"}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			before, _ := readRecord(t, mem, testPR)
			if tc.restart {
				listener, _, _ = newTestListener(subs)
				listener.Bucket, listener.Now = mem, func() time.Time { return now }
			} else {
				subs[testPR] = []string{"s1", "s2"}
			}
			if err := listener.Scan(); err != nil {
				t.Fatal(err)
			}
			after, _ := readRecord(t, mem, testPR)
			if !tc.restart && !slices.Contains(after.Observed, "s2") {
				t.Fatalf("the scan after s2 subscribed did not record it: %+v", after)
			}
			if !tc.standing && after.OwedSeq <= before.OwedSeq {
				t.Fatalf("the scan owed no read: before %+v, after %+v", before, after)
			}
		})
	}
}
