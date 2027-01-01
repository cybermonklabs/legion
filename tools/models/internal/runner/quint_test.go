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
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

func quintFixture(t *testing.T) (*session, selection.Model) {
	t.Helper()
	s, m, _ := fixture(t)
	m.Quint = manifest.Quint{Main: "model.qnt", Module: "main", Tests: []string{"model.qnt"}}
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}}
	m.Depths["ci"] = manifest.Depth{Exhaustive: &manifest.Search{}}
	s.env["QUINT"], s.env["QUINT_VERSION"], s.env["QUINT_EVALUATOR_VERSION"] = "/quint", "0.35.0", "0.8.0"
	return s, selection.Model{Model: m}
}

func TestCIScriptedPartUsesSeparateTestFileAndBounds(t *testing.T) {
	s, m := quintFixture(t)
	const script = "checks.qnt"
	m.Quint.Tests = []string{script}
	m.Leg = manifest.Leg{Part: manifest.PartScripted}
	m.Stages = []string{"typecheck", "test"}
	m.Depths["ci"] = manifest.Depth{Simulate: &manifest.Search{Main: "sim.qnt", Seed: "0x9518", Samples: "300"}}
	s.options.Jobs = 1
	file(t, s.Root, filepath.Join(m.Dir, script), "module separate_checks { run sampleTest = true }\n")

	var commands []string
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		commands = append(commands, c.Args[1])
		switch c.Args[1] {
		case "typecheck":
			if want := filepath.Join(c.Dir, m.Quint.Main); c.Args[2] != want {
				t.Errorf("quint typecheck file = %q, want %q", c.Args[2], want)
			}
			if err := os.WriteFile(c.Args[len(c.Args)-1], []byte(`{"stage":"typechecking","modules":[{}],"types":{}}`), 0o600); err != nil {
				t.Error(err)
				return checker.Output{Code: -1, Problem: err.Error()}
			}
			return checker.Output{}
		case "test":
			if want := filepath.Join(c.Dir, script); c.Args[2] != want {
				t.Errorf("quint test file = %q, want %q", c.Args[2], want)
			}
			for _, flag := range []string{"--seed=0x9518", "--max-samples=300"} {
				if !slices.Contains(c.Args[3:], flag) {
					t.Errorf("quint test missing %s: %v", flag, c.Args)
				}
			}
			return checker.Output{Text: "  1 passing (2ms)\n"}
		default:
			t.Errorf("unexpected Quint command: %v", c.Args)
			return checker.Output{Code: -1}
		}
	}

	s.model(t.Context(), m, nil)
	if want := []string{"typecheck", "test"}; !slices.Equal(commands, want) {
		t.Errorf("Quint commands = %v, want %v", commands, want)
	}
	if got := rowsOf(s.results.Rows); !slices.Equal(got, []string{"typecheck PASS", "test PASS"}) {
		t.Errorf("verdicts = %v, want passing typecheck and test", got)
	}
}

func TestCIFaultPartResumesWithTheSameSearchBounds(t *testing.T) {
	s, m := quintFixture(t)
	m.Leg = manifest.Leg{Name: "mutant", Part: manifest.PartFaults, Seed: "0x8877"}
	m.Stages = []string{"simulate"}
	m.Depths["ci"] = manifest.Depth{
		Simulate: &manifest.Search{Main: "sim.qnt", Module: "sim", Seed: "0x51a7", Samples: "10000", Steps: "40"},
	}
	m.Faults = []manifest.Fault{{Name: "unguarded", Patch: "model/guard.patch", Violates: "mutex"}}
	file(t, s.Root, "model/sim.qnt", "module sim {\n  val mutex = true\n}\n")
	file(t, s.Root, "model/guard.patch", "--- a/model/sim.qnt\n+++ b/model/sim.qnt\n@@ -1,3 +1,3 @@\n module sim {\n-  val mutex = true\n+  val mutex = false\n }\n")
	s.options.Jobs = 1
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		for _, arg := range []string{"run", "--seed=0x8877", "--max-samples=10000", "--max-steps=40", "--main", "sim", "--invariant=mutex", filepath.Join(c.Dir, "sim.qnt")} {
			if !slices.Contains(c.Args, arg) {
				t.Errorf("quint run missing %q: %v", arg, c.Args)
			}
		}
		if got, err := os.ReadFile(filepath.Join(c.Dir, "sim.qnt")); err != nil || !strings.Contains(string(got), "val mutex = false") {
			t.Errorf("simulation did not read the patched model: %s, %v", got, err)
		}
		return checker.Output{Code: 1, Text: "[violation] Found an issue (2ms).\n  ❌ mutex\n"}
	}
	s.model(t.Context(), m, nil)
	if rows := s.results.Rows; len(rows) != 1 || rows[0].Fault != "unguarded" || rows[0].Seed != "0x8877" || s.results.ExitCode() != 0 {
		t.Fatalf("fault results = %+v", rows)
	}
}

func TestSelectedSimulationAbsentAtDepthIsNoResult(t *testing.T) {
	s, m := quintFixture(t)
	m.Stages = []string{"typecheck", "simulate"}
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if c.Args[1] != "typecheck" {
			t.Fatal(c.Args)
		}
		if err := os.WriteFile(c.Args[len(c.Args)-1], []byte(`{"stage":"typechecking","modules":[{}],"types":{}}`), 0o600); err != nil {
			t.Fatal(err)
		}
		return checker.Output{Elapsed: new(250 * time.Millisecond)}
	}
	s.model(t.Context(), m, nil)
	rows := s.results.Rows
	if s.results.ExitCode() != 1 || len(rows) != 2 || !strings.HasPrefix(rows[0].Line(), "PASS fixture typecheck: ") || !strings.HasPrefix(rows[1].Line(), "NORESULT fixture mutex simulate: selected check did not produce a result") {
		t.Fatal(rows)
	}
}

func TestNotRunSearchHasNoTimeAndExitsThree(t *testing.T) {
	s, m := quintFixture(t)
	t.Setenv("MODELS_JAVA", "0")
	m.Stages = []string{"exhaustive"}
	m.Faults = []manifest.Fault{{Name: "planted", Violates: "mutex"}}
	s.Tools = func(java bool) (map[string]string, error) {
		if java {
			t.Fatal("requested Java")
		}
		return map[string]string{"QUINT": "/quint", "QUINT_VERSION": "0.35.0", "QUINT_EVALUATOR_VERSION": "0.8.0", "APALACHE_VERSION": "0.62.4"}, nil
	}
	s.Capture = func(context.Context, checker.Command) checker.Output {
		t.Fatal("started TLC without Java")
		return checker.Output{}
	}
	run(t, s.Runner, []selection.Model{m}, Options{Depth: "ci"}, 3)
	out := s.Stdout.(fmt.Stringer).String()
	if !strings.Contains(out, "NOTRUN fixture mutex exhaustive:") || !strings.Contains(out, "NOTRUN fixture mutex fault planted exhaustive:") || strings.Count(out, "completed=no]") != 2 || strings.Contains(out, "time=") {
		t.Fatal(out)
	}
}
