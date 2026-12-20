package redeliver

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// FixJitter makes every wait Run leaves after a sweep the interval less draw(interval/10), where
// duty.JitteredWithin draws at random in [0, interval/10), until the test ends. A draw of zero is a
// wait of exactly the interval.
func FixJitter(t *testing.T, draw func(n time.Duration) time.Duration) {
	t.Helper()
	saved := jittered
	jittered = func(d time.Duration) time.Duration { return d - draw(d/10) }
	t.Cleanup(func() { jittered = saved })
}

// PendingPrefix is the prefix every index entry key carries, and PendingKey is the entry key for
// guid due at at (index.go). A test outside the package builds a key or recognises one through
// these, so no test passes while the key the sweep writes drifts from the one it asserts.
const PendingPrefix = pendingPrefix

func PendingKey(at time.Time, guid string) string { return pendingKey(pendingPrefix, at, guid) }

// RecordKey is the key a sweeper of hook keeps its record of guid under, "" the App hook.
func RecordKey(hook, guid string) string { return (&Sweeper{Hook: hook}).recordKey(guid) }

// CursorOverlap is how far before its cursor a sweep starts (sweep.go), the margin a stray index
// entry must fall behind, with the minute its key is truncated to, before a sweep deletes it. A
// test reads the margin from here so it cannot drift from the one the sweep keeps.
const CursorOverlap = cursorOverlap

// ListingLookback is how far below the newest attempt the sweep before judged a running sweep
// lists (sweep.go). A test reads it from here so its count of the attempts a sweep lists cannot
// drift from the look-back the sweep keeps; the tests that hold the look-back to its value set
// their attempts at times of their own.
const ListingLookback = listingLookback

// LatenessCheckEvery is how often a running sweep lists back to its cursor less cursorOverlap to
// find failed attempts the look-back missed (sweep.go).
const LatenessCheckEvery = latenessCheckEvery

// Backoff is the pause on which the sweep bases the next request's due time.
var Backoff = backoff

// RunUnderLease is Run with exclusive in place of duty.Exclusive and no lease pool, for a test of
// the loop alone: its waits, the moment each sweep is due and what each sweep reports, with no
// statement of a real lease between them.
func (s *Sweeper) RunUnderLease(ctx context.Context, interval time.Duration, exclusive duty.ExclusiveFunc) {
	s.run(ctx, interval, nil, exclusive)
}
