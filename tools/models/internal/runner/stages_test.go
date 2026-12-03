package runner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

func routingJSON(t *testing.T, target any, text string) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), target); err != nil {
		t.Fatal(err)
	}
}

func TestStageBoundPropertyAndFaultRunOnlyThere(t *testing.T) {
	for _, stage := range []string{"simulate", "exhaustive"} {
		t.Run(stage, func(t *testing.T) {
			s, m := searchFixture(t)
			routingJSON(t, &m.Properties, `[{"Name":"mutex","Kind":"hold","Stage":"`+stage+`"}]`)
			f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
			f.Violates = "mutex"
			m.Faults = []manifest.Fault{f}
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if c.Args[0] == "git" {
					return checker.Capture(ctx, c)
				}
				if isTranspile(c) {
					return transpiledFrom(t, c)
				}
				actual, source := "simulate", ""
				if isTLC(c) {
					actual, source = "exhaustive", tlcSourceOf(t, c)
				} else {
					data, err := os.ReadFile(filepath.Join(c.Dir, "model.qnt"))
					if err != nil {
						t.Fatal(err)
					}
					source = strings.TrimSpace(string(data))
				}
				if actual != stage {
					t.Errorf("check ran in %s, want only %s", actual, stage)
				}
				if source == "fault" {
					if actual == "exhaustive" {
						return checker.Output{Text: tlcBad, Code: 1}
					}
					return checker.Output{Text: "[violation] Found an issue (3ms).\n ❌ mutex\n", Code: 1}
				}
				if actual == "exhaustive" {
					return checker.Output{Text: tlcOK}
				}
				return checker.Output{Text: simOK}
			}
			s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
			if len(s.results.Rows) != 2 {
				t.Fatal(s.results.Rows)
			}
			for _, row := range s.results.Rows {
				if row.Stage != stage || row.Verdict.Status != verdict.Pass {
					t.Fatal(row)
				}
			}
		})
	}
}

func TestExhaustiveFaultRunsOnlyInExhaustive(t *testing.T) {
	s, m := searchFixture(t)
	f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
	f.Violates = "mutex"
	routingJSON(t, &f, `{"Stage":"exhaustive"}`)
	m.Faults = []manifest.Fault{f}
	var commands []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if isTranspile(c) {
			return transpiledFrom(t, c)
		}
		if isTLC(c) {
			commands = append(commands, "tlc")
			return checker.Output{Text: tlcOK}
		}
		commands = append(commands, c.Args[1])
		return checker.Output{Text: simOK}
	}
	s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
	var faultStages []string
	for _, r := range s.results.Rows {
		if r.Fault != "" {
			faultStages = append(faultStages, r.Stage)
		}
	}
	// The baselines of the two stages run side by side; the fault's TLC run follows both.
	if !slices.Equal(faultStages, []string{"exhaustive"}) || !slices.Equal(slices.Sorted(slices.Values(commands)), []string{"run", "tlc", "tlc"}) || commands[len(commands)-1] != "tlc" {
		t.Fatalf("faults=%v commands=%v", faultStages, commands)
	}
}

// A fault whose own stage, or the stage its property names, is one the run's --stage leaves out is
// not part of the run. A selected fault that no selected stage can run still reports NOTRUN.
func TestFaultOfAStageTheRunLeavesOutIsNotRun(t *testing.T) {
	for _, tc := range []struct {
		name, kind, propStage, faultStage string
		stages                            []string
		faults                            []string
		exit                              int
	}{
		{"fault bound to simulate", "hold", "", "simulate", []string{"exhaustive"}, nil, 0},
		{"property bound to simulate", "hold", "simulate", "", []string{"exhaustive"}, nil, 0},
		{"fault bound to exhaustive", "hold", "", "exhaustive", []string{"simulate"}, nil, 0},
		{"property bound to exhaustive", "hold", "exhaustive", "", []string{"simulate"}, nil, 0},
		{"unstaged witness fault without exhaustive", "witness", "", "", []string{"simulate"}, []string{"exhaustive NOTRUN fault requires exhaustive"}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			// "other" keeps a check in the run when the stage mutex names is left out.
			m.Properties = []manifest.Property{{Name: "mutex", Kind: tc.kind, Stage: tc.propStage}, {Name: "other", Kind: "hold"}}
			f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
			f.Violates, f.Stage = "mutex", tc.faultStage
			m.Faults = []manifest.Fault{f}
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				switch {
				case c.Args[0] == "git":
					return checker.Capture(ctx, c)
				case isTranspile(c):
					return transpiledFrom(t, c)
				case isTLC(c):
					return checker.Output{Text: tlcOK}
				case tc.kind == "witness":
					return checker.Output{Text: simOK + "mutex was observed in 1 trace(s) out of 30 explored (3.33%)\n"}
				}
				return checker.Output{Text: simOK}
			}
			s.runSearchForTest(t, *m, tc.stages)
			var faults []string
			for _, row := range s.results.Rows {
				if row.Fault != "" {
					faults = append(faults, row.Stage+" "+row.Verdict.Status+" "+row.Verdict.Detail)
				}
			}
			if !slices.Equal(faults, tc.faults) || s.results.ExitCode() != tc.exit {
				t.Fatalf("exit=%d faults=%q, want exit %d and %q; rows: %+v", s.results.ExitCode(), faults, tc.exit, tc.faults, s.results.Rows)
			}
		})
	}
}

// A run whose --stage leaves the model no search still routes the faults of its searched
// properties: a fault whose stage, or whose property's stage, the run leaves out is not part of
// the run, and a fault no left-out stage names reports NOTRUN, so the run does not pass. A
// temporal property bound to a stage the run leaves out gets no row; an unstaged one is NOTRUN.
func TestFaultsAreRoutedWhereNoSearchRuns(t *testing.T) {
	s, m := searchFixture(t)
	ci := m.Depths["ci"]
	ci.Simulate = nil // A depth with TLC alone.
	m.Depths["ci"] = ci
	m.Properties = []manifest.Property{
		{Name: "live", Kind: "hold", Temporal: true},
		{Name: "guard", Kind: "hold", Temporal: true},
		{Name: "later", Kind: "hold", Temporal: true, Stage: "exhaustive"},
	}
	unstaged := faultPatch(t, s, "unstaged", "model/model.qnt", "baseline", "fault")
	unstaged.Violates = "live"
	staged := faultPatch(t, s, "staged", "model/model.qnt", "baseline", "other")
	staged.Violates, staged.Stage = "guard", "exhaustive"
	m.Faults = []manifest.Fault{unstaged, staged}
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if c.Args[1] != "typecheck" {
			t.Fatalf("a checker ran for a stage the run left out: %v", c.Args)
		}
		if err := os.WriteFile(c.Args[len(c.Args)-1], []byte(`{"stage":"typechecking","modules":[{}],"types":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		return checker.Output{}
	}
	s.runSearchForTest(t, *m, []string{"typecheck", "simulate"})
	var rows []string
	for _, row := range s.results.Rows {
		rows = append(rows, strings.TrimSpace(row.Property+" "+row.Fault+" "+row.Stage+" "+row.Verdict.Status+" "+row.Verdict.Detail))
	}
	want := []string{
		"typecheck PASS Quint checked types and effects",
		"live  exhaustive NOTRUN temporal properties require exhaustive",
		"guard  exhaustive NOTRUN temporal properties require exhaustive",
		"live unstaged exhaustive NOTRUN fault requires exhaustive",
	}
	if !slices.Equal(rows, want) || s.results.ExitCode() != 3 {
		t.Fatalf("exit=%d rows=%q, want exit 3 and %q", s.results.ExitCode(), rows, want)
	}
}

func TestDeferredBaselineDoesNotDropSimulateOnlyFault(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "first", Kind: "hold"}, {Name: "mutex", Kind: "hold"}}
	f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
	f.Violates = "mutex"
	routingJSON(t, &f, `{"Stage":"simulate"}`)
	m.Faults = []manifest.Fault{f}
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if isTranspile(c) {
			return transpiledFrom(t, c)
		}
		if isTLC(c) {
			return checker.Output{Text: tlcOK}
		}
		return checker.Output{Text: "[violation] Found an issue (3ms).\n ❌ first\n", Code: 1}
	}
	s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
	var faults int
	for _, row := range s.results.Rows {
		if row.Fault == f.Name {
			faults++
			if row.Stage != "simulate" || row.Verdict.Status != verdict.NoResult {
				t.Fatal(row)
			}
		}
	}
	if faults != 1 {
		t.Fatal(s.results.Rows)
	}
}

func TestSimulationNoResultIsNotDeferred(t *testing.T) {
	s, m := searchFixture(t)
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if isTranspile(c) {
			return checker.Output{Text: transpiled}
		}
		if isTLC(c) {
			return checker.Output{Text: tlcOK}
		}
		return checker.Output{Problem: "timed out", Code: -1}
	}
	s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
	if s.results.Rows[0].Verdict.Status != verdict.NoResult || s.results.ExitCode() != 1 {
		t.Fatal(s.results.Rows)
	}
}
