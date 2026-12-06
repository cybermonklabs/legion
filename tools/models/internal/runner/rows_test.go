package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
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

// heapOf is the heap a TLC command's JVM starts with.
func heapOf(c checker.Command) string {
	i := slices.IndexFunc(c.Args, func(arg string) bool { return strings.HasPrefix(arg, "-Xmx") })
	if i < 0 {
		return ""
	}
	return c.Args[i]
}

// A property's own heap reaches every run of it: its own TLC run, its fault's primary detection in
// the fault's tree, and another fault's observation of it there; a run of another property keeps
// the stage's heap, and the server of an Apalache check takes its property's.
func TestEachRunOfAPropertyTakesItsHeap(t *testing.T) {
	s, m := searchFixture(t)
	fs := withFakeServers(t, s)
	bounded := apalacheProperty("bounded", "hold")
	bounded.Heap = "5G"
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "live", Kind: "hold", Temporal: true, Stage: "exhaustive", Heap: "6G"}, bounded}
	planted := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
	planted.Violates, planted.Checks = "live", []manifest.Check{{Property: "mutex", Stage: "exhaustive"}}
	other := faultPatch(t, s, "other", "model/model.qnt", "baseline", "fault")
	other.Violates, other.Checks = "mutex", []manifest.Check{{Property: "live", Stage: "exhaustive"}}
	m.Faults = []manifest.Fault{planted, other}
	var runs []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		switch {
		case c.Args[0] == "git":
			return checker.Capture(ctx, c)
		case isTranspile(c):
			return transpiledFrom(t, c)
		case isVerify(c):
			return cleanRun.answer(t, c)
		}
		runs = append(runs, tlcSourceOf(t, c)+" "+tlcCheckOf(t, c)+" "+heapOf(c))
		if tlcSourceOf(t, c) == "fault" {
			return checker.Output{Text: tlcBad, Code: 12}
		}
		return checker.Output{Text: tlcOK}
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	slices.Sort(runs)
	want := []string{"baseline q_inv == mutex -Xmx2G", "baseline q_temporalProps == live -Xmx6G",
		"fault q_inv == mutex -Xmx2G", "fault q_inv == mutex -Xmx2G", "fault q_temporalProps == live -Xmx6G", "fault q_temporalProps == live -Xmx6G"}
	if !slices.Equal(runs, want) {
		t.Fatalf("TLC runs\n%s\nwant\n%s", strings.Join(runs, "\n"), strings.Join(want, "\n"))
	}
	var heaps []string
	for _, c := range fs.commands {
		if heap, ok := c.Env["JVM_ARGS"]; ok {
			heaps = append(heaps, heap)
		}
	}
	if len(heaps) == 0 || slices.ContainsFunc(heaps, func(heap string) bool { return heap != "-Xmx5G" }) {
		t.Fatalf("Apalache check servers started with %q, want each at the property's -Xmx5G", heaps)
	}
	for _, row := range s.results.Rows {
		want := "heap=2G"
		switch row.Property {
		case "live":
			want = "heap=6G"
		case "bounded":
			want = "steps=1 heap=5G"
		}
		if !strings.Contains(row.Bounds, want) {
			t.Errorf("%s row bounds %q, want %q", row.Property, row.Bounds, want)
		}
	}
}

// The depth's simulate timeout bounds each simulation command, the fault module's call among them,
// in place of the fixed ten minutes, and a row that reaches it has no result.
func TestTheSimulateTimeoutBoundsEachSimulation(t *testing.T) {
	for _, timeout := range []string{"", "45m"} {
		t.Run(cmp.Or(timeout, "default"), func(t *testing.T) {
			s, m := faultModuleFixture(t)
			m.Depths["ci"].Simulate.Timeout = timeout
			want := manifest.SimulateBound(timeout)
			var bounds []time.Duration
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				bounds = append(bounds, c.Timeout)
				if isFaultModuleCall(c) {
					return checker.Output{Text: "[ok] No violation found (3ms).\ncaught_no_guard was observed in 2 trace(s) out of 10000 explored (0.02%)\ncaught_double_enter was observed in 5 trace(s) out of 10000 explored (0.05%)\n"}
				}
				return timedOut(c)
			}
			s.runSearchForTest(t, *m, []string{"simulate"})
			if len(bounds) != 2 || bounds[0] != want || bounds[1] != want {
				t.Fatalf("simulation bounds %v, want two of %v", bounds, want)
			}
			for _, row := range s.results.Rows {
				named := strings.Contains(row.Bounds, " timeout=")
				if timeout != "" && !strings.Contains(row.Bounds, "threads=1 timeout="+timeout+" ") || timeout == "" && named {
					t.Errorf("row bounds %q", row.Bounds)
				}
			}
			if row := s.results.Rows[0]; row.Property != "mutex" || row.Verdict.Status != verdict.NoResult || row.Verdict.Detail != checker.TimedOutAfter(want) {
				t.Fatalf("a simulation at its bound: %s", row.Line())
			}
		})
	}
}

// rowsModel is the budget model with a second simulated observation, at a depth whose simulate
// stage names its timeout.
func rowsModel(t *testing.T, s *session) manifest.Model {
	t.Helper()
	const dir = "tests/models/budget"
	file(t, s.Root, dir+"/README.md", "")
	file(t, s.Root, dir+"/model.qnt", budgetModel)
	lines := strings.Split(budgetModel, "\n")
	patch := func(name, line string) string {
		path := dir + "/faults/" + name + ".patch"
		at := slices.Index(lines, "  val "+line+" = true")
		file(t, s.Root, path, fmt.Sprintf("--- a/%[1]s/model.qnt\n+++ b/%[1]s/model.qnt\n@@ -%[2]d,3 +%[2]d,3 @@\n %[3]s\n-%[4]s\n+  val %[5]s = false\n %[6]s\n",
			dir, at, lines[at-1], lines[at], line, lines[at+1]))
		return path
	}
	exhaustive := map[string]any{"workers": 1, "heap": "1G", "timeouts": map[string]any{"hold": "1m", "violate": "2m", "temporal": "4m", "fault": "5m", "transpile": "10s"}}
	model := map[string]any{
		"id": "budget", "kind": "quint", "protocol": "A counter whose checks the budget counts.", "owner": "DEMO-1", "dir": dir, "code": []any{},
		"quint": map[string]any{"main": "model.qnt", "module": "main", "tests": []any{}},
		"properties": []any{
			map[string]any{"name": "mutex", "kind": "hold"}, map[string]any{"name": "second", "kind": "hold"},
			map[string]any{"name": "induced", "kind": "hold", "stage": "exhaustive", "heap": "3G", "quint": map[string]any{"init": "anyInit"}},
			map[string]any{"name": "bounded", "kind": "hold", "stage": "exhaustive", "timeout": "7m", "quint": map[string]any{"backend": "apalache", "steps": 2}},
			map[string]any{"name": "expected", "kind": "violate", "timeout": "3m"}, map[string]any{"name": "live", "kind": "hold", "temporal": true},
		},
		"faults": []any{
			map[string]any{"name": "loose-bound", "patch": patch("loose-bound", "bounded"), "violates": "bounded"},
			map[string]any{"name": "no-mutex", "patch": patch("no-mutex", "mutex"), "violates": "mutex", "checks": []any{
				map[string]any{"property": "second", "stage": "simulate"},
				map[string]any{"property": "induced", "stage": "exhaustive", "co_violation": "the fault frees induced too"}}},
		},
		"inputs": []any{},
		"depths": map[string]any{
			"ci":   map[string]any{"limit": "5m", "simulate": map[string]any{"seed": "1", "samples": 10, "steps": 3}, "exhaustive": exhaustive},
			"deep": map[string]any{"simulate": map[string]any{"samples": 10, "steps": 3, "timeout": "3m"}, "exhaustive": exhaustive},
		},
	}
	data, err := json.Marshal(map[string]any{"schema": 1, "models": []any{model}})
	if err != nil {
		t.Fatal(err)
	}
	file(t, s.Root, manifest.Path, string(data))
	catalog, err := manifest.Load(t.Context(), s.Root)
	if err != nil {
		t.Fatal(err)
	}
	return catalog.Models()[0]
}

// Each row's run is one Job's: it runs the row's checks, its faults and their observations, with
// each baseline an observation reads in its stage, so none has no result for want of one; and the
// bounds of the commands it runs add up to the row's bound, simulations included.
func TestEachRowRunsAloneWithinItsBound(t *testing.T) {
	s, _ := searchFixture(t)
	withFakeServers(t, s)
	s.options.Depth = "deep"
	m := rowsModel(t, s)
	want := map[string][]string{
		"holds:model.qnt:main": {"second simulate", "mutex exhaustive", "second exhaustive", "induced exhaustive",
			"mutex no-mutex exhaustive", "second no-mutex simulate", "induced no-mutex exhaustive"},
		"holds:model.qnt:main:anyInit:step": {"induced exhaustive"},
		"bounded":                           {"bounded exhaustive", "bounded loose-bound exhaustive"},
		"expected":                          {"expected exhaustive"},
		"live":                              {"live exhaustive"},
	}
	if len(m.Rows("deep")) != len(want) {
		t.Fatalf("rows %+v", m.Rows("deep"))
	}
	for _, row := range m.Rows("deep") {
		t.Run(row.Name, func(t *testing.T) {
			s.results.Rows = nil
			var total time.Duration
			var commands []string
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if c.Args[0] == "git" {
					return checker.Capture(ctx, c)
				}
				total += c.Timeout
				source, _ := os.ReadFile(filepath.Join(c.Dir, "model.qnt"))
				switch {
				case isVerify(c):
					commands = append(commands, "verify "+c.Timeout.String())
					if strings.Contains(string(source), "bounded = false") {
						return counterexampleRun.answer(t, c)
					}
					return cleanRun.answer(t, c)
				case isTranspile(c):
					commands = append(commands, "compile "+c.Timeout.String())
					out := selectorTranspile(c)
					if strings.Contains(string(source), "mutex = false") {
						out.Text = strings.Replace(out.Text, "source: ", "source: patched ", 1)
					}
					return out
				case !isTLC(c):
					commands = append(commands, "simulate "+c.Timeout.String())
					return checker.Output{Text: simOK}
				}
				op := tlcCheckOf(t, c)
				commands = append(commands, "tlc "+op+" "+c.Timeout.String())
				if op == "q_inv == expected" || strings.HasPrefix(tlcSourceOf(t, c), "patched") && op != "q_inv == second" {
					return checker.Output{Text: tlcBad, Code: 12}
				}
				return checker.Output{Text: tlcOK}
			}
			run, r, _ := m.RowRun("deep", row.Name)
			s.model(t.Context(), selection.Model{Model: run, Stages: r.Stages()}, nil)
			var got []string
			for _, result := range s.results.Rows {
				got = append(got, strings.TrimSpace(result.Property+" "+result.Fault)+" "+result.Stage)
				if result.Verdict.Status == verdict.NoResult || result.Verdict.Status == verdict.NotRun {
					t.Errorf("%s", result.Line())
				}
			}
			if !slices.Equal(got, want[row.Name]) {
				t.Errorf("rows %q, want %q", got, want[row.Name])
			}
			if row.Bound.Cmp(big.NewInt(int64(total))) != 0 {
				t.Errorf("row bound %v, runner bounds %v: the commands\n%s", time.Duration(row.Bound.Int64()), total, strings.Join(commands, "\n"))
			}
		})
	}
}
