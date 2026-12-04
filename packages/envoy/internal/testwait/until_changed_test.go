package testwait

import (
	"os"
	"strings"
	"testing"
	"time"
)

// UntilChanged reads at its start, at each change its reading's source signals and once more at
// its end, and nowhere else, and gives up the margin before the test binary's deadline with its
// line on stderr and the same failure, naming its last reading. The child's waits read a clock the
// child moves (stepClock), which fires a wait's timer only once the wait waits on it (waitFrames),
// and the child reads which timers they armed. The wait begun an hour before the margin is handed a
// change after its first reading, reads again, then waits with no change coming: it must have armed
// one timer, for the margin, take its tick there, read once more and give up naming that reading.
// The wait begun at the margin must read once, arm nothing and give up. A wait that reads again with
// no change before its end, one whose timer is for another moment than the margin or is never
// waited on, one that does not read again at the margin, and one that reads twice or arms a timer
// past it, each fails a row of the child by name, at whatever speed the machine runs the child.
func TestUntilChangedReadsAtEachChangeAndGivesUpAtTheMargin(t *testing.T) {
	stdout, stderr := runChildMeantToFail(t, "TestUntilChangedChild")
	name := "TestUntilChangedChild/"
	ending := " 30s before the test binary's deadline"
	requireGaveUp(t, stdout, stderr, []string{
		"testwait: " + name + "before_the_margin: gave up waiting for a reading that changes once and never holds" + ending + "; last read: the reading at the margin",
		"testwait: " + name + "past_the_margin: gave up waiting for a reading past the margin" + ending + "; last read: the one reading past the margin",
	})
	for _, row := range []string{"read_at_the_change_and_at_the_margin", "past_the_margin_read_once_and_armed_nothing"} {
		if !strings.Contains(stdout, "--- PASS: "+name+row+" (") {
			t.Errorf("the child's row %s did not pass; its output:\n%s", row, stdout)
		}
	}
}

// TestUntilChangedChild is the child of TestUntilChangedReadsAtEachChangeAndGivesUpAtTheMargin. Its
// waits read a stepClock an hour before the margin. The first wait's first reading hands it a
// channel already closed, a change that came after that reading, and its second a channel nothing
// closes; a third reading before the margin fails the row and ends the wait. The wait's timer, once
// it waits on it, moves the clock to the margin, so the second wait begins there. It runs only when
// the parent re-executes this binary.
func TestUntilChangedChild(t *testing.T) {
	if os.Getenv(childEnv) == "" {
		t.Skip(childEnv + " is not set: this test is the child of TestUntilChangedReadsAtEachChangeAndGivesUpAtTheMargin")
	}
	end := childGiveUpAt(t)
	stepped := useStepClock(t, end.Add(-time.Hour))
	changed, never := make(chan struct{}), make(chan struct{})
	close(changed)
	reads := 0
	t.Run("before the margin", func(t *testing.T) {
		UntilChanged(t, "a reading that changes once and never holds", func() (string, bool, <-chan struct{}) {
			reads++
			switch reads {
			case 1:
				return "the first reading", false, changed
			case 2:
				return "the reading after the change", false, never
			}
			if now := stepped.Now(); now.Before(end) {
				t.Errorf("UntilChanged read %d times by %v, before the margin at %v, though no change came after its second reading", reads, now, end)
				return "a reading before the margin with no change", true, never
			}
			return "the reading at the margin", false, never
		})
	})
	t.Run("read at the change and at the margin", func(t *testing.T) {
		if reads != 3 {
			t.Errorf("UntilChanged read %d times, want 3: at its start, at the change, and once more at the margin", reads)
		}
		if armed := stepped.armed(); len(armed) != 1 || !armed[0].Equal(end) {
			t.Fatalf("UntilChanged armed timers for %v, want one, for the margin at %v", armed, end)
		}
		if timer := stepped.armedTimers()[0]; !timer.sent || timer.untaken {
			t.Errorf("UntilChanged gave up without waiting for its timer (fired %t, tick left untaken %t): it gave up before the margin at %v", timer.sent, timer.untaken, end)
		}
	})
	before, pastReads := len(stepped.armed()), 0
	t.Run("past the margin", func(t *testing.T) {
		UntilChanged(t, "a reading past the margin", func() (string, bool, <-chan struct{}) {
			pastReads++
			return "the one reading past the margin", false, never
		})
	})
	t.Run("past the margin read once and armed nothing", func(t *testing.T) {
		if pastReads != 1 {
			t.Errorf("UntilChanged begun at the margin read %d times, want 1: past the margin a wait asks once", pastReads)
		}
		if armed := stepped.armed()[before:]; len(armed) != 0 {
			t.Errorf("UntilChanged begun at the margin armed timers for %v, want none", armed)
		}
	})
}
