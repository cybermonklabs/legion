package redeliver

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// FixJitter makes every wait Run leaves after a sweep the interval less draw(interval/10), where
// jittered draws at random in [0, interval/10), until the test ends. A draw of zero is a wait of
// exactly the interval.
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

// UnderBudgetFloor says whether an answer leaving remaining of limit requests stops the sweep at the
// App's budget floor (budgetFloor).
func UnderBudgetFloor(limit, remaining int64) bool {
	return underBudgetFloor(githubapp.RateHeaders{Limit: limit, Remaining: remaining, HasLimit: true, HasRemaining: true})
}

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

// Backoff is the pause on which the sweep bases the next request's due time.
var Backoff = backoff

// SweepAndReport is one sweep of Run's loop and the line it logs, without the loop's waits, for a
// test that reads that line.
func (s *Sweeper) SweepAndReport(ctx context.Context) { s.sweepAndReport(ctx) }

// StampBucketBy makes now the clock of the bucket's server for s: the sweep reads it in place of
// the stamp the server puts on a write of the call allowance (bucketStamp), so a test's bucket
// keeps the test's clock, which the real server's stamps do not.
func (s *Sweeper) StampBucketBy(now func() time.Time) { s.bucketStamped = now }

// CallsFreeAfter is how long after a minute of the bucket's clock begins the calls charged to it
// stop counting against the hook's hourly allowance (callMinute.frees).
const CallsFreeAfter = callsLive

// LastCallsWithin is how near its expiry a due delivery is for its calls to be last calls, which
// may take the floors of the other calls and the reserve of the hook's hourly allowance
// (expiringWithin).
const LastCallsWithin = expiringWithin

// CallSend is the longest a GitHub call of a sweep may take from before its permit to its last
// send, and CallsRead the longest a sweep may take to read the bucket's clock (calls.go).
const (
	CallSend  = callSend
	CallsRead = callsRead
)

// HoldUntilRacing writes a hold until until as the budget floor does (updateHold with holdUntil),
// running racer once, after updateHold's first read of the hold and before its write, as another
// sweep that writes between them does.
func (s *Sweeper) HoldUntilRacing(ctx context.Context, until time.Time, racer func()) error {
	if err := s.openState(ctx); err != nil {
		return err
	}
	raced := false
	revise := holdUntil(until)
	_, err := s.updateHold(func(current hold) (hold, bool) {
		if !raced {
			raced = true
			racer()
		}
		return revise(current)
	})
	return err
}

// WidenCursorRacing widens the cursor until until as a sweep that measured a late failure does
// (updateState with widenedTo), running racer once, after the first read of the cursor and before
// its write, as another sweep that writes its cursor between them does.
func (s *Sweeper) WidenCursorRacing(ctx context.Context, until time.Time, racer func()) error {
	if err := s.openState(ctx); err != nil {
		return err
	}
	raced := false
	revise := widenedTo(until)
	_, err := updateState(s, cursorKey, "cursor", func(current cursorRecord) (cursorRecord, bool) {
		if !raced {
			raced = true
			racer()
		}
		return revise(current)
	})
	return err
}

// TakeLease takes or renews the hook's lease as a sweep's start does (leased), for a test that
// puts a lease in the bucket without a sweep, and says whether s holds it.
func (s *Sweeper) TakeLease(ctx context.Context) (bool, error) {
	if err := s.openState(ctx); err != nil {
		return false, err
	}
	_, held, err := s.leased(ctx)
	return held, err
}
