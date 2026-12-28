package horizontest

import (
	"fmt"
	"testing"
	"time"
)

// TestSilenceEndsNoWaitOnTheHorizon: a horizon that says nothing for 4 s ends no wait on it. The
// horizon never warns and the watch has no probe. A limit on silence that is shorter than 4 s fails
// the test by name, and a longer one does not. It needs no database.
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
