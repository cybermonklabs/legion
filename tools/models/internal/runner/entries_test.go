package runner

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

func TestTraceModuleFindsWitnessesWhileHoldsAndFaultsKeepTheirEntries(t *testing.T) {
	for _, sameFile := range []bool{true, false} {
		t.Run(map[bool]string{true: "same main", false: "different main"}[sameFile], func(t *testing.T) {
			s, m := searchFixture(t)
			m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "reached", Kind: "witness"}, {Name: "broken", Kind: "violate"}}
			f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
			f.Violates = "mutex"
			m.Faults = []manifest.Fault{f}
			routingJSON(t, m.Depths["ci"].Simulate, `{"Module":"wide","TraceModule":"main"}`)
			if !sameFile {
				m.Depths["ci"].Simulate.Main = "other.qnt"
				file(t, s.Root, "model/other.qnt", "baseline\n")
			}
			var calls []string
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if c.Args[0] == "git" {
					return checker.Capture(ctx, c)
				}
				if isTranspile(c) {
					return transpiledFrom(t, c)
				}
				call, source := describe(t, c), sourceOf(t, c)
				calls = append(calls, call)
				if c.Args[1] == "run" {
					switch {
					case strings.Contains(call, "--witnesses"):
						return checker.Output{Text: "[ok] No violation found (3ms).\nreached was observed in 1 trace(s) out of 100 explored\n"}
					case strings.Contains(call, "broken"):
						return checker.Output{Text: "[violation] Found an issue (3ms).\n ❌ broken\n", Code: 1}
					}
					// This fault is found in simulation too, but wide is not TLC's main.
					if source == "fault" {
						return checker.Output{Text: "[violation] Found an issue (3ms).\n ❌ mutex\n", Code: 1}
					}
					return checker.Output{Text: simOK}
				}
				if strings.Contains(call, "reached") {
					return checker.Output{Text: tlcWitness, Code: 1}
				}
				if strings.Contains(call, "broken") || source == "fault" {
					return checker.Output{Text: tlcBad, Code: 1}
				}
				return checker.Output{Text: tlcOK}
			}
			s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
			// The two stages run side by side, so each keeps its own order; the fault runs after both.
			wantSim := []string{"run wide --invariants mutex", "run main --no-invariant --witnesses reached", "run main --invariant=broken"}
			wantTLC := []string{"tlc main q_inv == mutex"}
			if !sameFile {
				wantTLC = append(wantTLC, "tlc main q_noObservation0 == ~reached", "tlc main q_inv == broken")
			}
			wantFault := []string{"run wide --invariant=mutex", "tlc main q_inv == mutex"}
			baseline := calls[:max(0, len(calls)-len(wantFault))]
			stage := func(prefix string) []string {
				return slices.DeleteFunc(slices.Clone(baseline), func(call string) bool { return !strings.HasPrefix(call, prefix) })
			}
			if len(calls) != len(wantSim)+len(wantTLC)+len(wantFault) || !slices.Equal(stage("run "), wantSim) || !slices.Equal(stage("tlc "), wantTLC) ||
				!slices.Equal(calls[len(baseline):], wantFault) {
				t.Fatalf("calls=%q want simulation %q, TLC %q, then the fault %q", calls, wantSim, wantTLC, wantFault)
			}
			for _, row := range s.results.Rows {
				wantModule := "main"
				if row.Stage == "simulate" && row.Property == "mutex" {
					wantModule = "wide"
				}
				if !strings.Contains(row.Bounds, "module="+wantModule) || row.Verdict.Status != verdict.Pass {
					t.Fatal(row)
				}
			}
		})
	}
}

func TestTemporalModuleRoutesTemporalPropertiesAndFaults(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "eventually", Kind: "hold", Temporal: true}}
	f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
	f.Violates = "eventually"
	m.Faults = []manifest.Fault{f}
	routingJSON(t, m.Depths["ci"].Exhaustive, `{"Main":"bounds.qnt","Module":"safety","TemporalModule":"live"}`)
	file(t, s.Root, "model/bounds.qnt", "bounds\n")
	var calls []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if isTranspile(c) {
			if file := c.Args[len(c.Args)-1]; filepath.Base(file) != "bounds.qnt" {
				t.Errorf("transpiled %s, want the stage's main bounds.qnt", file)
			}
			return transpiledFrom(t, c)
		}
		calls = append(calls, describe(t, c))
		if c.Args[1] == "run" {
			return checker.Output{Text: simOK}
		}
		if sourceOf(t, c) == "fault" {
			return checker.Output{Text: "Error: Temporal property q_temporalProps was violated.\n", Code: 1}
		}
		return checker.Output{Text: tlcOK}
	}
	s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
	var live int
	for _, r := range s.results.Rows {
		if r.Property == "eventually" {
			live++
			if r.Stage != "exhaustive" || !strings.Contains(r.Bounds, "main=bounds.qnt module=live") || r.Verdict.Status != verdict.Pass {
				t.Fatal(r)
			}
		}
	}
	if live != 2 || len(calls) != 4 {
		t.Fatalf("rows=%+v calls=%v", s.results.Rows, calls)
	}
}
