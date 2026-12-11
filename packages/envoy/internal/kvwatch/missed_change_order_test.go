package kvwatch

import (
	"testing"
	"time"
)

// armedAtTimer is a Timer that records when, on the test's monotonic clock, its wait would fire.
type armedAtTimer struct{ at time.Duration }

func (*armedAtTimer) Stop() bool { return true }

// A wall-clock correction does not change the send order or postpone the deadline of an already
// answered, unapplied probe. Elapsed outage time already uses both clocks: a probe answered behind
// the copy arms the missed change 30 s after its send, and a newer probe, sent 2 s later on the
// monotonic clock but an hour earlier on a wall clock stepped back, keeps the older probe's place
// and its deadline.
func TestAWallClockStepBackKeepsTheOldestMissedChangeDeadline(t *testing.T) {
	wall := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mono := time.Duration(0)
	w := &Watcher{
		generation:    1,
		following:     true,
		resumable:     true,
		missedChange:  30 * time.Second,
		probeInterval: 2 * time.Second,
		now:           func() time.Time { return wall },
		monotonic:     func() time.Duration { return mono },
		after: func(delay time.Duration, _ func()) Timer {
			return &armedAtTimer{at: mono + delay}
		},
	}
	w.showLocked(1, 10, w.instantOf(wall))
	mono += 2 * time.Second
	wall = wall.Add(-time.Hour + 2*time.Second)
	w.showLocked(1, 20, w.instantOf(wall))
	timer, ok := w.missedTimer.(*armedAtTimer)
	if !ok || timer.at != 30*time.Second {
		t.Fatalf("after a newer probe sent across a wall-clock step back, missed-change deadline=%v, want monotonic 30s from the oldest send; a newer send postponed the bound", timer)
	}
}
