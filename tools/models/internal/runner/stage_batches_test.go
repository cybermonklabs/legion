package runner

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func TestStageBoundHoldsStayInTheirOwnBatches(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "sampleOnly", Kind: "hold", Stage: "simulate"}, {Name: "tlcOnly", Kind: "hold", Stage: "exhaustive"}, {Name: "both", Kind: "hold"}}
	var calls []string
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if isTranspile(c) {
			return checker.Output{Text: transpiled}
		}
		calls = append(calls, describe(t, c))
		if isTLC(c) {
			return checker.Output{Text: tlcOK}
		}
		return checker.Output{Text: simOK}
	}
	s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
	// The two stages run side by side, so their calls come in either order.
	if want := []string{"run main --invariants sampleOnly both", "tlc main q_inv == tlcOnly /\\ both"}; !slices.Equal(slices.Sorted(slices.Values(calls)), want) {
		t.Fatalf("calls=%v want=%v", calls, want)
	}
}

// A TLC check that waits for its property's simulated row enters the stage's pool only once that
// row is decided, so two checks whose simulations still run hold none of its two task workers, and
// a later check whose simulation missed starts TLC at once in the free slots. The rows keep their
// order. On the fake clock the simulations of v1 and v2 run until v3's TLC run starts, or 10s.
func TestAWaitingTLCCheckHoldsNoTaskWorker(t *testing.T) {
	s, m := searchFixture(t)
	s.options.Jobs = 4
	m.Depths["ci"].Exhaustive.Workers = "2" // Two task workers in the exhaustive stage.
	m.Properties = []manifest.Property{{Name: "v1", Kind: "violate"}, {Name: "v2", Kind: "violate"}, {Name: "v3", Kind: "violate"}}
	var mu sync.Mutex
	var events []string
	note := func(event string) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, event)
	}
	synctest.Test(t, func(t *testing.T) {
		v3TLC := make(chan struct{}) // Made in the bubble, so a wait for it lets the fake clock run.
		var once sync.Once
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			switch {
			case c.Args[0] == "git":
				return checker.Capture(ctx, c)
			case isTranspile(c):
				return transpiledFrom(t, c)
			case isTLC(c):
				if strings.Contains(tlcCheckOf(t, c), "v3") {
					note("v3 TLC started")
					once.Do(func() { close(v3TLC) })
				}
				return checker.Output{Text: tlcBad, Code: 12}
			case slices.Contains(c.Args, "--invariant=v3"):
				return checker.Output{Text: simOK} // A sampled miss: TLC decides.
			}
			select { // The simulations of v1 and v2, still running.
			case <-v3TLC:
			case <-time.After(10 * time.Second):
			}
			note("a simulation ended")
			return checker.Output{Text: simOK}
		}
		s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
	})
	if len(events) == 0 || events[0] != "v3 TLC started" {
		t.Errorf("events %q, want v3's TLC run before either other simulation ends", events)
	}
	var rows []string
	for _, row := range s.results.Rows {
		rows = append(rows, row.Stage+" "+row.Property+" "+row.Verdict.Status)
	}
	want := []string{"simulate v1 " + verdict.Deferred, "simulate v2 " + verdict.Deferred, "simulate v3 " + verdict.Deferred,
		"exhaustive v1 " + verdict.Pass, "exhaustive v2 " + verdict.Pass, "exhaustive v3 " + verdict.Pass}
	if !slices.Equal(rows, want) || s.results.ExitCode() != 0 {
		t.Fatalf("rows %q exit %d, want %q exit 0", rows, s.results.ExitCode(), want)
	}
}
