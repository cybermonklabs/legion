package testwait

import (
	"context"
	"errors"
	"testing"
	"time"
)

// BoundArm ends each call where a wait gives up (GiveUpAt), whatever bound the product hands it, a
// bound shorter than any span a test runs in and one longer than any deadline alike; the call's
// own context still ends it, and the function the arm returns releases it.
func TestBoundArmEndsACallWhereAWaitGivesUpWhateverItsBound(t *testing.T) {
	end, bounded := GiveUpAt(t)
	for _, bound := range []time.Duration{time.Nanosecond, 1000 * time.Hour} {
		ctx, cancel := BoundArm(t)(context.Background(), bound)
		deadline, has := ctx.Deadline()
		cancel()
		if has != bounded || !deadline.Equal(end) {
			t.Fatalf("given a bound of %s the arm ends the call at %v (%t), want the moment a wait gives up, %v (%t)", bound, deadline, has, end, bounded)
		}
		if err := ctx.Err(); !errors.Is(err, context.Canceled) {
			t.Fatalf("the arm's release left the call's context at %v, want context.Canceled", err)
		}
	}
	caller, leave := context.WithCancel(context.Background())
	ctx, cancel := BoundArm(t)(caller, time.Second)
	defer cancel()
	leave()
	if err := ctx.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("the call's context outlived its caller's: its error is %v, want context.Canceled", err)
	}
}
