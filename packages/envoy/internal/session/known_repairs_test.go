package session

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The store tells WithKnownSessionRepairs the end of each background repair attempt: a failed one
// with its error, though it logs nothing, and the one that opens the bucket with nil. A test that
// moves the store's clock itself reads a failed attempt here, where nothing else shows it.
func TestTheStoreReportsEachRepairAttemptsEnd(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	// Every report is kept: the retry makes one each 20 ms, and a dropped one could be the nil the
	// row waits for.
	var mu sync.Mutex
	var reports []error
	read := func() []error {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(reports)
	}
	known, err := OpenKnownSessions(t.Context(), conn, WithKnownSessionReplicas(1),
		withKnownSessionRetry(20*time.Millisecond, 20*time.Millisecond),
		WithKnownSessionRepairs(func(err error) {
			mu.Lock()
			defer mu.Unlock()
			reports = append(reports, err)
		}))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	if known.Opened() || !known.bucketMissing.Load() {
		t.Fatalf("control: the store did not find its bucket missing (opened %t, missing %t), so this test says nothing", known.Opened(), known.bucketMissing.Load())
	}

	failed := testwait.Until(t, "the report of a repair attempt on the missing bucket", func() ([]error, bool) {
		got := read()
		return got, len(got) > 0
	})
	if !errors.Is(failed[0], bus.ErrBucketMissing) {
		t.Fatalf("a repair attempt on the missing bucket was reported as %v, want bus.ErrBucketMissing", failed[0])
	}
	if slices.Contains(failed, nil) {
		t.Fatalf("an attempt on the missing bucket was reported as opening it: %v", failed)
	}

	bustest.ProvisionURL(t, uri, 1)
	testwait.Until(t, "the report of the repair attempt that opens the created bucket", func() ([]error, bool) {
		got := read()
		return got, slices.Contains(got, nil)
	})
	if known.Unreadable() || known.BucketMissing() {
		t.Fatalf("an attempt was reported as opening the bucket, but the store has no watcher (unreadable %t, missing %t)", known.Unreadable(), known.BucketMissing())
	}
}
