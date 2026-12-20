package mergestate

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

func seedRetirementRecord(t *testing.T, listener *Listener, b *memBucket) {
	t.Helper()
	r := confirmedRecord(time.Unix(100, 0))
	if _, _, err := update(b, testPR, true, func(current *Record) error { *current = r; return nil }); err != nil {
		t.Fatal(err)
	}
}

func observeRetirementClose(t *testing.T, listener *Listener, merged bool) {
	t.Helper()
	body := pullRequestBody("closed", "closed", "main")
	body["pull_request"].(map[string]any)["merged"] = merged
	if err := observeBody(context.Background(), listener, "pull_request", body); err != nil {
		t.Fatal(err)
	}
}

func TestReviewClosedTransientStateCompactsOnlyAfterObservedCloseBound(t *testing.T) {
	now := time.Unix(100, 0)
	listener, b, _ := newTestListener(staticSubscribers{})
	listener.Now = func() time.Time { return now }
	seedRetirementRecord(t, listener, b)
	observeRetirementClose(t, listener, false)
	for _, age := range []time.Duration{0, 60*24*time.Hour - time.Millisecond} {
		now = time.Unix(100, 0).Add(age)
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		if _, kept := readRecord(t, b, testPR); !kept {
			t.Fatalf("closed identity was deleted after only %s", age)
		}
	}
	now = time.Unix(100, 0).Add(60 * 24 * time.Hour)
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if r, kept := readRecord(t, b, testPR); !kept || r.ClosedAt != 0 || r.Owed || len(r.Delivered["h"]) != 1 {
		t.Fatalf("closed compaction lost sent identity or kept transient work: kept=%t record=%+v", kept, r)
	}
}

func TestReviewMergedIdentityIsDeletedAndNotRescannedWhileSubscribed(t *testing.T) {
	listener, b, _ := newTestListener(staticSubscribers{testPR: {"s1"}})
	listener.Now = func() time.Time { return time.Unix(100, 0) }
	seedRetirementRecord(t, listener, b)
	observeRetirementClose(t, listener, true)
	for range 2 {
		if err := listener.Scan(); err != nil {
			t.Fatal(err)
		}
		if _, kept := readRecord(t, b, testPR); kept {
			t.Fatal("a merged pull request retains or recreates its identity record")
		}
	}
}

func TestReviewAnOpenIdentityNeverExpires(t *testing.T) {
	listener, b, _ := newTestListener(staticSubscribers{})
	listener.Now = func() time.Time { return time.Unix(100, 0).Add(3650 * 24 * time.Hour) }
	seedRetirementRecord(t, listener, b)
	if err := listener.Scan(); err != nil {
		t.Fatal(err)
	}
	if _, kept := readRecord(t, b, testPR); !kept {
		t.Fatal("an open pull request lost its identity")
	}
}

type retirementRaceBucket struct {
	Bucket
	beforeRetire func()
}

func (b *retirementRaceBucket) retire() {
	if f := b.beforeRetire; f != nil {
		b.beforeRetire = nil
		f()
	}
}

func (b *retirementRaceBucket) Delete(key string, revision uint64) error {
	b.retire()
	return b.Bucket.Delete(key, revision)
}

func (b *retirementRaceBucket) Update(key string, value []byte, revision uint64) (uint64, error) {
	b.retire()
	return b.Bucket.Update(key, value, revision)
}

func TestReviewObservedReopenWinsAgainstClosedCompaction(t *testing.T) {
	now := time.Unix(100, 0)
	subs := staticSubscribers{}
	listener, b, _ := newTestListener(subs)
	listener.Now = func() time.Time { return now }
	seedRetirementRecord(t, listener, b)
	observeRetirementClose(t, listener, false)
	now = now.Add(60 * 24 * time.Hour)
	subs[testPR] = []string{"s1"}
	race := &retirementRaceBucket{Bucket: b}
	race.beforeRetire = func() {
		if err := observeBody(context.Background(), listener, "pull_request", pullRequestBody("reopened", "open", "main")); err != nil {
			t.Fatal(err)
		}
	}
	listener.Bucket = race
	if err := listener.Scan(); err != nil && !errors.Is(err, nats.ErrKeyRevisionMismatch) {
		t.Fatal(err)
	}
	if race.beforeRetire != nil {
		t.Fatal("the control never reached the compare-and-swap compaction race")
	}
	if r, kept := readRecord(t, b, testPR); !kept || !r.Owed {
		t.Fatalf("the observed reopen lost its record: kept=%t record=%+v", kept, r)
	}
}

// TestReviewDeleteRetainsANewerGenerationOnJetStreamAndInMemory holds KV.Delete, the stream purge
// that retires a merged record, and the in-memory bucket the other tests use to one rule: a delete
// removes the generations through its revision, keeps a newer one, and is no error on a key that
// holds none.
func TestReviewDeleteRetainsANewerGenerationOnJetStreamAndInMemory(t *testing.T) {
	_, url := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	if err := Open(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		bucket Bucket
	}{{"jetstream", &Bound{Client: client}}, {"memory", newMemBucket()}} {
		t.Run(tc.name, func(t *testing.T) {
			b, key := tc.bucket, Key(testPR)
			first, err := b.Create(key, []byte(`{"owed":true}`))
			if err != nil {
				t.Fatal(err)
			}
			second, err := b.Update(key, []byte(`{"owed":false}`), first)
			if err != nil {
				t.Fatal(err)
			}
			if err := b.Delete(key, first); err != nil {
				t.Fatalf("a delete through an older revision: %v, want no error", err)
			}
			value, revision, err := b.Get(key)
			if err != nil || revision != second || string(value) != `{"owed":false}` {
				t.Fatalf("a delete through revision %d left value=%s revision=%d err=%v, want the newer generation %d", first, value, revision, err, second)
			}
			if err := b.Delete(key, second); err != nil {
				t.Fatalf("a delete through the current revision: %v", err)
			}
			if _, _, err := b.Get(key); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("a read after the delete: %v, want %v", err, nats.ErrKeyNotFound)
			}
			if err := b.Delete(key, second); err != nil {
				t.Fatalf("a delete of a key that holds nothing: %v, want no error", err)
			}
			if _, err := b.Create(key, []byte(`{}`)); err != nil {
				t.Fatalf("a create after the delete: %v", err)
			}
		})
	}
}
