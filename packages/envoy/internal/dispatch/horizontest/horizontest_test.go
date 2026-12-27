package horizontest

import (
	"fmt"
	"testing"
	"time"
)

// TestSilenceEndsNoWaitOnTheHorizon: a horizon that says nothing ends no wait on it. Here the
// horizon never warns and the watch has no probe, and the result comes only after a silence longer
// than the soonest a held horizon can have said so - its stallAfter and its warnEvery (StallWarning
// each) and the 2 s bound on the diagnosis warnStall runs before it logs - so any bound on silence
// that leaves a held horizon time to say so fails the row by name. It needs no database.
func TestSilenceEndsNoWaitOnTheHorizon(t *testing.T) {
	t.Parallel()
	const silence = 4 * time.Second
	arrived := make(chan string, 1)
	late := time.AfterFunc(silence, func() { arrived <- "the result" })
	defer late.Stop()
	what := fmt.Sprintf("a result sent after %v in which the horizon said nothing", silence)
	if got := Wait(t, what, arrived, func() []Warning { return nil }, "dispatch_test_silence", nil, nil); got != "the result" {
		t.Fatalf("Wait answered %q, want the result", got)
	}
}
