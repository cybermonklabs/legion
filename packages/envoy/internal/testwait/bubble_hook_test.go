package testwait

import (
	"strings"
	"testing"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

// A spent give-up inside a bubble names a wall-clock bound that ended while its test still runs.
// The outer test takes only that deadline bound and waits for its timer through the hook before
// entering the bubble, whose fake clock cannot establish the end of a wall-clock bound.
func TestABubbleObserverNamesAWallBoundThatEnded(t *testing.T) {
	deadline, bounded := t.Deadline()
	if !bounded {
		t.Fatal("this row needs the test binary's deadline, for Bounded to take a deadline bound: run it under a -timeout")
	}
	shared.ResetForTest()
	t.Cleanup(shared.ResetForTest)
	Bounded(t, unbounded, time.Until(deadline)-2*time.Second)
	Until(t, "the wall-clock bound's own timer to run", func() (bool, bool) {
		ran := shared.BoundTimersRan(t)
		return ran, ran
	})

	var line string
	Bubble(t, func(t testing.TB) {
		now := time.Now()
		line, _, _ = strings.Cut(shared.Diagnostics(t, shared.Wait{
			Began: now, End: now.Add(-time.Second), Spent: true, EndDescription: "the observer's end",
		}), "\n")
	})
	t.Logf("the bubble observer's collateral line: %s", line)
	named := ": " + t.Name() + ", waiting for a wait of its own until the end of the bound of "
	if !strings.Contains(line, named) || !strings.Contains(line, " testwait.Bounded gave at bubble_hook_test.go:") {
		t.Errorf("the bubble observer's collateral line does not name the wall-clock bound whose timer ran; want a line holding %q: %s", named, line)
	}
}
