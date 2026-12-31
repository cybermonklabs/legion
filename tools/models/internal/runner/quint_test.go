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
	"github.com/sjawhar/legion/tools/models/internal/verdict"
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

func TestScriptedPartTypechecksTheModelInTheCleanTest(t *testing.T) {
	for _, tc := range []struct {
		name, module       string
		code, parseCode    int
		wantType, wantTest string
		commands           []string
	}{
		{"successful command", "checks", 0, 0, verdict.Pass, verdict.Pass, []string{"parse", "test"}},
		{"failed command with passing output", "checks", 1, 0, verdict.NoResult, verdict.NoResult, []string{"parse", "test"}},
		{"completed failed test", "checks", 1, 0, verdict.Pass, verdict.Fail, []string{"parse", "test"}},
		{"model parse error with passing script", "checks", 0, 1, verdict.Fail, verdict.Pass, []string{"parse", "test"}},
		{"module name differs from file name", "other", 0, 0, verdict.Pass, verdict.Pass, []string{"typecheck", "test"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := quintFixture(t)
			m.Leg = manifest.Leg{Part: manifest.PartScripted}
			m.Stages = []string{"typecheck", "test"}
			m.Quint.Tests = []string{"checks.qnt"}
			depth := manifest.Depth{Simulate: &manifest.Search{Seed: "0x9518", Samples: "300"}}
			script := "module " + tc.module + " { run sampleTest = true }\n"
			file(t, s.Root, "model/checks.qnt", script)
			s.slots = newSlots(1)
			var commands []string
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				commands = append(commands, c.Args[1])
				if c.Args[1] == "typecheck" {
					if err := os.WriteFile(c.Args[len(c.Args)-1], []byte(`{"stage":"typechecking","modules":[{}],"types":{}}`), 0o600); err != nil {
						t.Error(err)
						return checker.Output{Code: 1}
					}
					return checker.Output{}
				}
				if c.Args[1] == "parse" {
					if filepath.Base(c.Args[2]) != m.Quint.Main {
						t.Errorf("parse must use the model as its entry: %v", c.Args)
					}
					if tc.parseCode != 0 {
						return checker.Output{Code: tc.parseCode, Text: "Error [QNT000]: extraneous input '}'\n  at model.qnt:2:1\n"}
					}
					return checker.Output{}
				}
				if c.Args[1] != "test" {
					t.Errorf("unexpected command: %v", c.Args)
					return checker.Output{Code: 1}
				}
				got, err := os.ReadFile(c.Args[2])
				hasImport := strings.Contains(string(got), `import main as Model from "./model"`)
				if err != nil || !strings.HasPrefix(string(got), script) || hasImport != (tc.commands[0] == "parse") {
					t.Errorf("clean test input %q: %s, %v", c.Args[2], got, err)
				}
				if filepath.Base(c.Args[2]) != "checks.qnt" || !strings.Contains(strings.Join(c.Args[3:], " "), "--seed=0x9518 --max-samples=300") {
					t.Errorf("clean test command changed its entry or bounds: %v", c.Args)
				}
				if tc.wantTest == verdict.Fail {
					return checker.Output{Code: tc.code, Text: "  1) sampleTest failed after 1 sample\n  1 failed\n"}
				}
				return checker.Output{Code: tc.code, Text: "  1 passing (2ms)\n"}
			}
			if err := s.quintChecks(t.Context(), m, depth, modelChecks{}); err != nil {
				t.Fatal(err)
			}
			rows := s.results.Rows
			if !slices.Equal(commands, tc.commands) || len(rows) != 2 ||
				rows[0].Stage != "typecheck" || rows[0].Verdict.Status != tc.wantType ||
				rows[1].Stage != "test" || rows[1].Verdict.Status != tc.wantTest {
				t.Fatalf("commands %v, results %v", commands, rows)
			}
			if tc.parseCode != 0 && (s.results.ExitCode() == 0 || !strings.Contains(rows[0].Verdict.Trace, "model.qnt:2:1")) {
				t.Fatalf("parse error did not fail the model check with a locator: %v", rows)
			}
			got, err := os.ReadFile(filepath.Join(s.Root, "model/checks.qnt"))
			if err != nil || string(got) != script {
				t.Fatalf("changed test source: %s, %v", got, err)
			}
		})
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
