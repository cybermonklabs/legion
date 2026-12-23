package delivery

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A take-over's read under its consumer lease whose answer never comes (readHeld) ends at
// takeOverCallTimeout, 3 s on the hold's clock, and the take-over then gives its lease up. The
// durable is missing, so the take-over's reads under the lease are the durable's, answered "not
// found", and then the stream's (readStreamEnds), whose reply the row withholds. The intake's hold
// clock is a fake only the row moves: the read's bound is armed on it 3 s after the read began, and
// once the row moves the clock there the read ends, the attempt returns, and another process's try
// takes the lease.
//
// The control is the code of c88e5ff8, where the read under the lease had no bound of its own: none
// is armed on the hold clock, and the row gives up at its wait for that bound.
func TestATakeOversReadThatDrawsNoAnswerEndsAtTheCallBoundAndGivesTheLeaseUp(t *testing.T) {
	t.Parallel()
	r := newLeaseLossRig(t)
	ctx := testwait.Context(t)
	holdClock := r.d.holdClock.(*clocktest.Fake)
	bound := holdClock.Now().Add(takeOverCallTimeout)
	held := r.hold.Hold("$JS.API.STREAM.INFO." + bus.Stream)

	attempted := make(chan struct{})
	go func() {
		defer close(attempted)
		r.d.attempt(ctx)
	}()
	testwait.Receive(t, "the hold to withhold the take-over's read of the stream", held.Withheld())
	holdClock.AwaitArmedAt(t, "the bound of the take-over's read under its lease", bound)
	var lines lockedBuffer
	if r.tryLease(ctx, slog.New(slog.NewJSONHandler(&lines, nil))) {
		t.Fatal("another process's try took the consumer lease while the take-over's read waited, want it held")
	}
	holdClock.Set(bound)
	testwait.Receive(t, "the attempt to end once its read's bound passed", attempted)
	if failed, ok := r.loggedError("dispatch delivery: read the stream's ends to take NATS consumer over"); !ok || !strings.Contains(failed, "deadline exceeded") {
		t.Fatalf("the take-over logged its read's end %q (%v), want it ended at its bound", failed, ok)
	}
	if !r.tryLease(ctx, slog.New(slog.NewJSONHandler(&lines, nil))) {
		t.Fatalf("another process's try did not take the consumer lease once the take-over's read had ended: %v", loggedMessages(loggedRecords(&lines)))
	}
}
