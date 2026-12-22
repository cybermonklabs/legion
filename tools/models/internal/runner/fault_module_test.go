package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

const faultModuleBounds = "samples=10000 steps=30 threads=1 main=faults_ci.qnt module=faults_ci"

// faultModuleFixture plants two faults, each with its patch, at a ci depth that names a fault module.
func faultModuleFixture(t *testing.T) (*session, *manifest.Model) {
	t.Helper()
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "exclusive", Kind: "hold"}}
	for _, f := range []struct{ name, violates string }{{"no-guard", "mutex"}, {"double-enter", "exclusive"}} {
		fault := faultPatch(t, s, f.name, "model/model.qnt", "baseline", f.name)
		fault.Violates = f.violates
		m.Faults = append(m.Faults, fault)
	}
	file(t, s.Root, "model/faults_ci.qnt", "module faults_ci {}\n")
	m.Depths["ci"] = manifest.Depth{Simulate: &manifest.Search{Seed: "0x6542", Samples: "100", Steps: "12"},
		Faults: &manifest.FaultModule{Main: "faults_ci.qnt", Module: "faults_ci", Samples: "10000", Steps: "30"}}
	return s, m
}

func isFaultModuleCall(c checker.Command) bool { return slices.Contains(c.Args, "faults_ci") }

func faultRows(rows []report.Row) []report.Row {
	return slices.DeleteFunc(slices.Clone(rows), func(row report.Row) bool { return row.Fault == "" })
}

func TestTypecheckFailsAFaultModuleWithATypeError(t *testing.T) {
	s, m := faultModuleFixture(t)
	var files []string
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if c.Args[1] != "typecheck" {
			t.Fatalf("a checker ran for a stage the run left out: %v", c.Args)
		}
		file := filepath.Base(c.Args[2])
		files = append(files, file)
		result, code := `{"stage":"typechecking","modules":[{}],"types":{}}`, 0
		if file == "faults_ci.qnt" {
			result, code = `{"errors":[{"message":"Trying to unify (int, int) => int with <a & b>"}]}`, 1
		}
		if err := os.WriteFile(c.Args[len(c.Args)-1], []byte(result), 0o600); err != nil {
			t.Fatal(err)
		}
		return checker.Output{Code: code}
	}
	s.runSearchForTest(t, *m, []string{"typecheck"})
	var rows []string
	for _, row := range s.results.Rows {
		if row.Stage == "typecheck" {
			rows = append(rows, strings.SplitN(row.Line(), " [backend=", 2)[0]+" "+row.Bounds)
		}
	}
	want := []string{"PASS fixture typecheck: Quint checked types and effects main=model.qnt", "FAIL fixture typecheck: Quint reported errors main=faults_ci.qnt"}
	if !slices.Equal(files, []string{"model.qnt", "faults_ci.qnt"}) || !slices.Equal(rows, want) || s.results.ExitCode() != 1 {
		t.Fatalf("typechecked %v; rows %q, want %q; exit %d", files, rows, want, s.results.ExitCode())
	}
}

func TestFaultModuleRowsCatchOrHaveNoResultAndTimeTheCallOnce(t *testing.T) {
	s, m := faultModuleFixture(t)
	skip := faultPatch(t, s, "skip-guard", "model/model.qnt", "baseline", "skip-guard")
	skip.Violates = "mutex" // mutex's second fault, so its end event shows whether the call counts once.
	m.Faults = append(m.Faults, skip)
	model := selected(*m, "simulate")
	s.results.Models = []selection.Model{model}
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if isFaultModuleCall(c) {
			return checker.Output{Text: "[ok] No violation found (3ms).\ncaught_no_guard was observed in 31 trace(s) out of 10000 explored (0.31%)\n" +
				"caught_skip_guard was observed in 4 trace(s) out of 10000 explored (0.04%)\n", Elapsed: new(2 * time.Second)}
		}
		return checker.Output{Text: simOK, Elapsed: new(time.Second)}
	}
	s.model(t.Context(), model, nil)
	rows := faultRows(s.results.Rows)
	if len(rows) != 3 {
		t.Fatalf("fault rows = %+v", rows)
	}
	caught, missed, alsoCaught := rows[0], rows[1], rows[2]
	if caught.Property != "mutex" || caught.Fault != "no-guard" || caught.Stage != "simulate" || caught.Verdict.Status != verdict.Pass ||
		caught.Verdict.Detail != "caught: observed caught_no_guard" || caught.Bounds != faultModuleBounds || caught.Seed != "0x6542" ||
		caught.Elapsed == nil || *caught.Elapsed != 2*time.Second {
		t.Errorf("caught fault row = %+v", caught)
	}
	if missed.Property != "exclusive" || missed.Fault != "double-enter" || missed.Stage != "simulate" || missed.Verdict.Status != verdict.NoResult ||
		missed.Verdict.Detail != "no trace reached caught_double_enter in 10000 samples" || !missed.Verdict.Searched ||
		missed.Verdict.Explored == nil || *missed.Verdict.Explored != 10000 || s.results.ExitCode() != 1 {
		t.Errorf("unreached fault row = %+v, exit %d", missed, s.results.ExitCode())
	}
	if alsoCaught.Property != "mutex" || alsoCaught.Fault != "skip-guard" || alsoCaught.Verdict.Status != verdict.Pass ||
		alsoCaught.Elapsed == nil || *alsoCaught.Elapsed != 2*time.Second {
		t.Errorf("second caught fault row of mutex = %+v", alsoCaught)
	}
	const line = "PASS fixture mutex fault no-guard simulate: caught: observed caught_no_guard [backend=quint 0.35.0 / rust-evaluator 0.8.0; bounds=" +
		faultModuleBounds + "; seed=0x6542; completed=yes; samples=10000; time=2.0s]"
	if stdout := s.Stdout.(fmt.Stringer).String(); !strings.Contains(stdout, line+"\n") {
		t.Errorf("stdout lacks %q:\n%s", line, stdout)
	}
	var labels []string
	for _, timing := range s.results.Timings[m.ID] {
		labels = append(labels, timing.Label)
	}
	if want := []string{"simulate (hold samples=100 steps=12 threads=1)", "simulate (fault module samples=10000 steps=30 threads=1)"}; !slices.Equal(labels, want) {
		t.Errorf("timings = %v, want the fault module's call once: %v", labels, want)
	}
	summary := s.results.Summary()
	for _, text := range []string{
		"- `fixture`: 3.0s total checker time.\n",
		// The span after the time comes from the real clock.
		"  - simulate (fault module samples=10000 steps=30 threads=1): 2.0s, ",
		"- `fixture` / `mutex` / fault `no-guard` (simulate): **PASS** — caught: observed caught_no_guard; samples=10000; time=2.0s\n",
		"- `fixture` / `exclusive` / fault `double-enter` (simulate): **NORESULT** — no trace reached caught_double_enter in 10000 samples; samples=10000; time=2.0s\n",
		"- `fixture` / `mutex` / fault `skip-guard` (simulate): **PASS** — caught: observed caught_skip_guard; samples=10000; time=2.0s\n",
	} {
		if strings.Count(summary, text) != 1 {
			t.Errorf("summary lacks one %q:\n%s", text, summary)
		}
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := s.results.Write(path); err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	var ends []string
	for _, e := range reportEvents(t, path) {
		for _, row := range rows {
			if e.Action == "output" && e.Test == row.Property && e.Output == row.Line()+"\n" {
				found[row.Fault] = true
			}
		}
		if e.Test == "mutex" && e.Elapsed != nil {
			ends = append(ends, fmt.Sprintf("%s %.2f", e.Action, *e.Elapsed))
		}
	}
	if !found["no-guard"] || !found["double-enter"] || !found["skip-guard"] {
		t.Errorf("report events lack fault rows: %v", found)
	}
	// The hold call's 1.0s and the fault module's 2.0s, which each of mutex's two faults shows.
	if want := []string{"pass 3.00"}; !slices.Equal(ends, want) {
		t.Errorf("mutex end events = %v, want %v", ends, want)
	}
}

func TestFaultModuleCallThatDidNotCompleteHasNoResult(t *testing.T) {
	for _, tc := range []struct {
		name   string
		out    checker.Output
		detail string
	}{
		{"timed out", checker.Output{Text: "caught_no_guard was observed in 1 trace(s) out of 40 explored\n", Code: -1, Problem: "timed out"}, "timed out"},
		{"no completion line", checker.Output{Text: "error: [QNT404] Name 'caught_no_guard' not found\n", Code: 1}, "no checker result for witnesses (exit 1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := faultModuleFixture(t)
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				if isFaultModuleCall(c) {
					return tc.out
				}
				return checker.Output{Text: simOK}
			}
			s.runSearchForTest(t, *m, []string{"simulate"})
			rows := faultRows(s.results.Rows)
			if len(rows) != 2 || s.results.ExitCode() != 1 {
				t.Fatalf("fault rows = %+v, exit %d", rows, s.results.ExitCode())
			}
			for i, row := range rows {
				if row.Fault != m.Faults[i].Name || row.Stage != "simulate" || row.Verdict.Status != verdict.NoResult || row.Verdict.Detail != tc.detail ||
					!strings.Contains(row.Line(), "completed=no") {
					t.Errorf("row = %+v", row)
				}
			}
		})
	}
}

func TestFaultModuleGatesAFaultWhosePropertyDidNotPassUnpatched(t *testing.T) {
	s, m := faultModuleFixture(t)
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		switch {
		case isFaultModuleCall(c):
			return checker.Output{Text: "[ok] No violation found (3ms).\ncaught_no_guard was observed in 3 trace(s) out of 10000 explored\ncaught_double_enter was observed in 4 trace(s) out of 10000 explored\n", Elapsed: new(time.Second)}
		case slices.Contains(c.Args, "--invariants"):
			return checker.Output{Text: "[violation] Found an issue (2ms).\n  ❌ mutex\n", Code: 1}
		}
		return checker.Output{Text: simOK}
	}
	s.runSearchForTest(t, *m, []string{"simulate"})
	rows := faultRows(s.results.Rows)
	if len(rows) != 2 {
		t.Fatalf("fault rows = %+v", rows)
	}
	if gated := rows[0]; gated.Fault != "no-guard" || gated.Verdict.Status != verdict.NoResult || gated.Verdict.Detail != unpatched || gated.Elapsed != nil || gated.Seed != "" {
		t.Errorf("fault of the failed property = %+v", gated)
	}
	if judged := rows[1]; judged.Fault != "double-enter" || judged.Verdict.Status != verdict.Pass || judged.Verdict.Detail != "caught: observed caught_double_enter" {
		t.Errorf("fault of the passing property = %+v", judged)
	}
}
