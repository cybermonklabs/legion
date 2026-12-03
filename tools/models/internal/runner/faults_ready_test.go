package runner

import (
	"context"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

const tlcTemporalViolated = "Error: Temporal properties were violated.\n"

// A planted fault starts once the baselines of its own property are decided, while another
// property's TLC run still goes: the fault of mutex runs beside live's baseline. Its control: the
// fault of live waits for live's baseline. The rows and their order are those of a run where the
// faults start after both stages. With --jobs 1 every fault still starts after both stages.
func TestAFaultStartsOnceItsOwnPropertysBaselinesAreDecided(t *testing.T) {
	for _, tc := range []struct {
		name        string
		jobs        int
		liveRunsFor time.Duration // How long live's baseline waits for the fault of mutex to start.
		beside      bool          // Whether the fault of mutex must start while live's baseline runs.
	}{
		{"jobs 4", 4, 10 * time.Second, true},
		{"jobs 1", 1, 100 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			s.options.Jobs = tc.jobs
			m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "live", Kind: "hold", Temporal: true}}
			for _, f := range []struct{ name, violates string }{{"fault-mutex", "mutex"}, {"fault-live", "live"}} {
				fault := faultPatch(t, s, f.name, "model/model.qnt", "baseline", f.name)
				fault.Violates = f.violates
				m.Faults = append(m.Faults, fault)
			}
			var liveEnded atomic.Bool
			mutexFaultStarted := make(chan struct{})
			var once sync.Once
			var mu sync.Mutex
			var events []string
			note := func(event string) {
				mu.Lock()
				defer mu.Unlock()
				events = append(events, event)
			}
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				switch {
				case c.Args[0] == "git":
					return checker.Capture(ctx, c)
				case isTranspile(c):
					return transpiledFrom(t, c)
				}
				live := strings.HasPrefix(tlcCheckOf(t, c), "q_temporalProps ==")
				switch source := tlcSourceOf(t, c); {
				case source == "baseline" && !live:
					return checker.Output{Text: tlcOK}
				case source == "baseline":
					select {
					case <-mutexFaultStarted:
					case <-time.After(tc.liveRunsFor):
					}
					note("live baseline ended")
					liveEnded.Store(true)
					return checker.Output{Text: tlcOK}
				case source == "fault-mutex":
					note("mutex fault started")
					once.Do(func() { close(mutexFaultStarted) })
					return checker.Output{Text: tlcBad, Code: 12}
				default:
					if !liveEnded.Load() {
						t.Error("the fault of live started before live's baseline ended")
					}
					note("live fault started")
					return checker.Output{Text: tlcTemporalViolated, Code: 13}
				}
			}
			s.runSearchForTest(t, *m, []string{"exhaustive"})
			want := []string{"mutex fault started", "live baseline ended", "live fault started"}
			if !tc.beside {
				want = []string{"live baseline ended", "mutex fault started", "live fault started"}
			}
			if !slices.Equal(events, want) {
				t.Errorf("events %q, want %q", events, want)
			}
			var rows []string
			for _, row := range s.results.Rows {
				rows = append(rows, strings.Join(strings.Fields(row.Property+" "+row.Fault+" "+row.Verdict.Status), " "))
			}
			if want := []string{"mutex " + verdict.Pass, "live " + verdict.Pass, "mutex fault-mutex " + verdict.Pass, "live fault-live " + verdict.Pass}; !slices.Equal(rows, want) || s.results.ExitCode() != 0 {
				t.Fatalf("rows %q exit %d, want %q exit 0", rows, s.results.ExitCode(), want)
			}
		})
	}
}

// A fault of a property that a passing simulated witness decides, which TLC then does not check,
// starts once that witness's row is decided, before an unrelated simulation ends: the fault of
// reached runs while mutex's simulation still goes. Its control, a sampled miss of reached, still
// waits for reached's TLC row. On the fake clock mutex's simulation runs until the fault starts, or
// 10s.
func TestAFaultStartsOnceASimulatedWitnessSettlesItsProperty(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sampled string // What the simulation of reached says.
		events  []string
	}{
		{"a passing witness", simOK + "reached was observed in 1 trace(s) out of 30 explored (3.33%)\n",
			[]string{"reached fault started", "mutex simulation ended"}},
		{"a sampled miss", "[warning] No violation found, but no trace reached reached (2ms).\n",
			[]string{"reached TLC ended", "reached fault started", "mutex simulation ended"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			s.options.Jobs = 4
			m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "reached", Kind: "witness"}}
			fault := faultPatch(t, s, "fault-reached", "model/model.qnt", "baseline", "fault-reached")
			fault.Violates = "reached"
			m.Faults = []manifest.Fault{fault}
			var once sync.Once
			var mu sync.Mutex
			var events []string
			note := func(event string) {
				mu.Lock()
				defer mu.Unlock()
				events = append(events, event)
			}
			synctest.Test(t, func(t *testing.T) {
				faultStarted := make(chan struct{}) // Made in the bubble, so a wait for it lets the fake clock run.
				s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
					switch {
					case c.Args[0] == "git":
						return checker.Capture(ctx, c)
					case isTranspile(c):
						return transpiledFrom(t, c)
					case slices.Contains(c.Args, "--witnesses"):
						return checker.Output{Text: tc.sampled}
					case !isTLC(c):
						select { // mutex's simulation, unrelated to reached.
						case <-faultStarted:
						case <-time.After(10 * time.Second):
						}
						note("mutex simulation ended")
						return checker.Output{Text: simOK}
					}
					witness := strings.HasPrefix(tlcCheckOf(t, c), "q_noObservation")
					switch source := tlcSourceOf(t, c); {
					case source == "baseline" && !witness:
						return checker.Output{Text: tlcOK}
					case source == "baseline":
						note("reached TLC ended")
						return checker.Output{Text: tlcWitness, Code: 1}
					}
					note("reached fault started")
					once.Do(func() { close(faultStarted) })
					return checker.Output{Text: tlcOK} // The patched model reaches no trace of reached.
				}
				s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
			})
			if !slices.Equal(events, tc.events) {
				t.Errorf("events %q, want %q", events, tc.events)
			}
			var faults []string
			for _, row := range s.results.Rows {
				if row.Fault != "" {
					faults = append(faults, row.Stage+" "+row.Property+" "+row.Verdict.Status)
				}
			}
			if want := []string{"exhaustive reached " + verdict.Pass}; !slices.Equal(faults, want) || s.results.ExitCode() != 0 {
				t.Fatalf("fault rows %q exit %d, want %q exit 0; rows %v", faults, s.results.ExitCode(), want, s.results.Rows)
			}
		})
	}
}
