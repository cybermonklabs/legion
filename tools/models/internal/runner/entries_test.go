package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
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
				module := c.Args[slices.Index(c.Args, "--main")+1]
				flags := strings.Join(c.Args[slices.Index(c.Args, "--main")+2:], " ")
				calls = append(calls, c.Args[1]+" "+module+" "+flags)
				data, err := os.ReadFile(filepath.Join(c.Dir, "model.qnt"))
				if err != nil {
					t.Fatal(err)
				}
				if c.Args[1] == "run" {
					switch {
					case strings.Contains(flags, "--witnesses"):
						return checker.Output{Text: "[ok] No violation found (3ms).\nreached was observed in 1 trace(s) out of 100 explored\n"}
					case strings.Contains(flags, "broken"):
						return checker.Output{Text: "[violation] Found an issue (3ms).\n ❌ broken\n", Code: 1}
					}
					// This fault is found in simulation too, but wide is not TLC's main.
					if string(data) == "fault\n" {
						return checker.Output{Text: "[violation] Found an issue (3ms).\n ❌ mutex\n", Code: 1}
					}
					return checker.Output{Text: simOK}
				}
				if strings.Contains(flags, "reached") {
					return checker.Output{Text: tlcWitness, Code: 1}
				}
				if strings.Contains(flags, "broken") || string(data) == "fault\n" {
					return checker.Output{Text: tlcBad, Code: 1}
				}
				return checker.Output{Text: tlcOK}
			}
			s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
			want := []string{"run wide --invariants mutex", "run main --no-invariant --witnesses reached", "run main --invariant=broken", "verify main --invariants mutex"}
			if !sameFile {
				want = append(want, "verify main --no-invariant --observation=reached", "verify main --invariant=broken")
			}
			want = append(want, "run wide --invariant=mutex", "verify main --invariant=mutex")
			if !slices.Equal(calls, want) {
				t.Fatalf("calls=%q want=%q", calls, want)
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
		at := slices.Index(c.Args, "--main")
		calls = append(calls, c.Args[at-1]+" "+c.Args[at+1]+" "+strings.Join(c.Args[at+2:], " "))
		data, err := os.ReadFile(filepath.Join(c.Dir, "model.qnt"))
		if err != nil {
			t.Fatal(err)
		}
		if c.Args[1] == "run" {
			return checker.Output{Text: simOK}
		}
		if string(data) == "fault\n" {
			return checker.Output{Text: "Error: Temporal property eventually was violated.\n", Code: 1}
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
