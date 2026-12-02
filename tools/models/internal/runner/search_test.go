package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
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

const simOK = "[ok] No violation found (3ms).\nChecked invariants: mutex\n"
const tlcOK = "Model checking completed. No error has been found.\n9 states generated, 5 distinct states found, 0 states left on queue.\n[ok] No violation found (43ms).\n"
const tlcBad = "Error: Invariant q_inv is violated.\nError: The behavior up to this point is:\nState 1: <Initial predicate>\n[violation] Found an issue (40ms).\n"
const tlcWitness = "Error: Invariant q_noObservation0 is violated.\n[observed] Observed reached (1ms).\n"

func TestExhaustiveWithoutJavaPrintsBuildJobForBaselineAndFault(t *testing.T) {
	s, m := searchFixture(t)
	s.java = false
	m.Faults = []manifest.Fault{{Name: "no-guard", Violates: "mutex"}}
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		t.Fatalf("started an exhaustive checker without Java: %v", c.Args)
		return checker.Output{}
	}
	s.model(t.Context(), selected(*m, "exhaustive"), nil)
	if len(s.results.Rows) != 2 || s.results.ExitCode() != 3 {
		t.Fatal(s.results.Rows)
	}
	for _, row := range s.results.Rows {
		line := row.Line()
		if row.Verdict.Status != verdict.NotRun || !strings.Contains(line, "go -C tools run ./models/cmd/models job fixture --depth ci --stage exhaustive --image ") ||
			!strings.Contains(line, " | kubectl -n <the build namespace> create -f -") ||
			!strings.Contains(line, `"Build Jobs" in tests/models/README.md`) || !strings.HasSuffix(line, "completed=no]") || strings.Contains(line, "; time=") {
			t.Fatal(line)
		}
	}
}

func searchFixture(t *testing.T) (*session, *manifest.Model) {
	t.Helper()
	s, selected := quintFixture(t)
	m := &selected.Model
	s.java, s.apalache = true, "0.62.4"
	s.options.Jobs = 1
	m.Depths["ci"] = manifest.Depth{Simulate: &manifest.Search{Seed: "0x51a7", Samples: "100", Steps: "12"}, Exhaustive: &manifest.Search{
		Workers: "1", Heap: "2G",
		Timeouts: map[string]string{"hold": manifest.DefaultTLCTimeout, "violate": manifest.DefaultTLCTimeout,
			"temporal": manifest.DefaultTLCTimeout, "witness": manifest.DefaultTLCTimeout, "fault": manifest.DefaultTLCTimeout},
	}}
	return s, m
}

func faultPatch(t *testing.T, s *session, name, target, before, after string) manifest.Fault {
	t.Helper()
	path := "patches/" + name + ".patch"
	file(t, s.Root, target, before+"\n")
	file(t, s.Root, path, "--- a/"+target+"\n+++ b/"+target+"\n@@ -1 +1 @@\n-"+before+"\n+"+after+"\n")
	return manifest.Fault{Name: name, Patch: path}
}

func withSampleMiss(t *testing.T, exhaustive bool) *session {
	t.Helper()
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "first", Kind: "hold"}, {Name: "expected", Kind: "violate"}, {Name: "reached", Kind: "witness"}}
	f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
	f.Violates = "first"
	m.Faults = []manifest.Fault{f}
	stages := []string{"simulate"}
	if exhaustive {
		stages = append(stages, "exhaustive")
	}
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		tlc := c.Args[1] == "verify"
		if slices.Contains(c.Args, "--no-invariant") {
			if tlc {
				return checker.Output{Text: tlcWitness, Code: 1}
			}
			return checker.Output{Text: "[not observed] No trace reached reached (5ms).\n", Code: 1}
		}
		data, err := os.ReadFile(filepath.Join(c.Dir, "model.qnt"))
		if err != nil {
			t.Error(err)
		}
		if tlc {
			if slices.Contains(c.Args, "--invariant=expected") || string(data) == "fault\n" {
				return checker.Output{Text: tlcBad, Code: 1}
			}
			return checker.Output{Text: tlcOK}
		}
		return checker.Output{Text: simOK}
	}
	s.runSearchForTest(t, *m, stages)
	return s
}

func selected(m manifest.Model, stages ...string) selection.Model {
	return selection.Model{Model: m, Stages: stages}
}
func (s *session) runSearchForTest(t *testing.T, m manifest.Model, stages []string) {
	t.Helper()
	s.model(t.Context(), selected(m, stages...), nil)
}

func TestSampledSearchTLCDecidesWhatSimulationDidNotFind(t *testing.T) {
	s := withSampleMiss(t, true)
	if s.results.ExitCode() != 0 {
		t.Fatal(s.results.Rows)
	}
	var stages = map[string][]string{}
	for _, r := range s.results.Rows {
		stages[r.Property+"/"+r.Fault] = append(stages[r.Property+"/"+r.Fault], r.Verdict.Status)
	}
	if !slices.Equal(stages["first/"], []string{verdict.Pass, verdict.Pass}) {
		t.Fatal(stages)
	}
	for _, key := range []string{"expected/", "reached/", "first/planted"} {
		if !slices.Equal(stages[key], []string{verdict.Deferred, verdict.Pass}) {
			t.Fatal(stages)
		}
	}
}

func TestSampledSearchAloneDoesNotPassWithoutDecidingTrace(t *testing.T) {
	s := withSampleMiss(t, false)
	if s.results.ExitCode() != 3 {
		t.Fatal(s.results.Rows)
	}
	count := 0
	for _, r := range s.results.Rows {
		if r.Property == "first" && r.Fault == "" {
			continue
		}
		if r.Verdict.Status != verdict.NotRun || !r.Verdict.Searched {
			t.Fatal(r)
		}
		count++
	}
	if count != 3 {
		t.Fatal(s.results.Rows)
	}
}

func TestNoopFixtureFaultEscapesAtCI(t *testing.T) {
	s, m := searchFixture(t)
	f := faultPatch(t, s, "acquire-without-guard", "model/model.qnt", "module main {}", "module main {}")
	f.Violates = "mutex"
	m.Faults = []manifest.Fault{f}
	s.options.Jobs = 1
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		data, err := os.ReadFile(filepath.Join(c.Dir, "model.qnt"))
		if err != nil || string(data) != "module main {}\n" {
			t.Errorf("%q %v", data, err)
		}
		if c.Args[1] == "verify" {
			return checker.Output{Text: tlcOK}
		}
		return checker.Output{Text: simOK}
	}
	s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
	var faults []string
	for _, r := range s.results.Rows {
		if r.Fault != "" {
			faults = append(faults, r.Verdict.Status+" "+r.Stage)
		}
	}
	if !slices.Equal(faults, []string{"DEFERRED simulate", "FAIL exhaustive"}) || !strings.Contains(s.Stdout.(fmt.Stringer).String(), "FAIL fixture mutex fault acquire-without-guard exhaustive: fault escaped") {
		t.Fatal(s.results.Rows)
	}
	if trees, err := filepath.Glob(filepath.Join(s.work, "tree-*")); err != nil || len(trees) != 0 {
		t.Fatalf("left scratch trees: %v, %v", trees, err)
	}
}

func TestGroupedHoldViolationRerunsOnlyUnresolvedSimulation(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "first", Kind: "hold"}, {Name: "second", Kind: "hold"}, {Name: "third", Kind: "hold"}}
	var flags []string
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		flag := strings.Join(c.Args[slices.Index(c.Args, "--main")+2:], " ")
		flags = append(flags, flag)
		if flag == "--invariants first second third" {
			return checker.Output{Text: "[violation] Found an issue (2ms).\n  ❌ second\n  ❌ third\n", Code: 1}
		}
		return checker.Output{Text: simOK}
	}
	s.runSearchForTest(t, *m, []string{"simulate"})
	if !slices.Equal(flags, []string{"--invariants first second third", "--invariant=first"}) {
		t.Fatal(flags)
	}
	for i, status := range []string{verdict.Pass, verdict.Fail, verdict.Fail} {
		if r := s.results.Rows[i]; r.Verdict.Status != status || r.Property != m.Properties[i].Name {
			t.Fatal(r)
		}
	}
}

func TestTLCRerunsCombinedHoldAndUsesKindBounds(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "first", Kind: "hold"}, {Name: "second", Kind: "hold"}, {Name: "expected", Kind: "violate"}, {Name: "live", Kind: "hold", Temporal: true}, {Name: "reached", Kind: "witness"}}
	m.Depths["ci"].Exhaustive.Timeouts = map[string]string{"hold": "1s", "violate": "2s", "temporal": "3s", "witness": "4s", "fault": "5s"}
	f := faultPatch(t, s, "fault", "model/model.qnt", "before", "after")
	f.Violates = "first"
	m.Faults = []manifest.Fault{f}
	var calls []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		flag := strings.Join(c.Args[slices.Index(c.Args, "--main")+2:], " ")
		calls = append(calls, flag+" "+c.Timeout.String())
		config, err := os.ReadFile(c.Args[slices.Index(c.Args, "--tlc-config")+1])
		var settings map[string]any
		if err != nil || json.Unmarshal(config, &settings) != nil || settings["workers"] != float64(1) || settings["maxHeap"] != "-Xmx2G" {
			t.Errorf("bad config: %s %v", config, err)
		}
		switch flag {
		case "--invariants first second", "--invariant=second", "--invariant=expected":
			return checker.Output{Text: tlcBad, Code: 1}
		case "--invariant=first":
			if c.Timeout == 5*time.Second {
				return checker.Output{Text: tlcBad, Code: 1}
			}
		case "--no-invariant --observation=reached":
			return checker.Output{Text: tlcWitness, Code: 1}
		}
		return checker.Output{Text: tlcOK}
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	want := []string{"--invariants first second 1s", "--invariant=first 1s", "--invariant=second 1s", "--invariant=expected 2s", "--no-invariant --temporal=live 3s", "--no-invariant --observation=reached 4s", "--invariant=first 5s"}
	if !slices.Equal(calls, want) {
		t.Fatalf("got %v, want %v", calls, want)
	}
	for i, status := range []string{verdict.Pass, verdict.Fail, verdict.Pass, verdict.Pass, verdict.Pass, verdict.Pass} {
		if r := s.results.Rows[i]; r.Verdict.Status != status {
			t.Fatal(r)
		}
	}
}

func TestApalacheVersionReadOnce(t *testing.T) {
	s, m := searchFixture(t)
	s.apalache, s.java = "", false
	calls := 0
	s.Capture = func(context.Context, checker.Command) checker.Output {
		calls++
		return checker.Output{Text: "0.62.4\n"}
	}
	for _, name := range []string{"first", "second"} {
		m.ID = name
		q, err := s.newSearch(t.Context(), *m, "exhaustive", *m.Depths["ci"].Exhaustive)
		if err != nil || !strings.Contains(q.backend, "Apalache 0.62.4") {
			t.Fatalf("search: %v %v", q, err)
		}
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}

func TestSimulationOnlyEndsDecidedPropertiesWithPass(t *testing.T) {
	for _, tc := range []struct {
		name, depth string
		stages      []string
	}{
		{name: "depth_sim", depth: "sim"},
		{name: "ci_stage_simulate", depth: "ci", stages: []string{"simulate"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			m.Properties = []manifest.Property{
				{Name: "mutex", Kind: "hold"},
				{Name: "reached", Kind: "witness"},
				{Name: "expected", Kind: "violate"},
			}
			path := filepath.Join(t.TempDir(), "report.jsonl")
			options := Options{Depth: tc.depth, Jobs: 1, Report: path}
			choose := selection.Options{All: true, Depth: tc.depth, Jobs: options.Jobs, Stages: tc.stages}
			if tc.depth == "sim" {
				options.Seed, options.Samples = "0x51a7", 100
				choose.Seed, choose.Samples = &options.Seed, &options.Samples
			}
			models, err := selection.Select(t.Context(), s.Root, []manifest.Model{*m}, choose, nil, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			s.Tools = func(_ context.Context, _ string, java bool, _ io.Writer) (map[string]string, error) {
				if java {
					t.Fatal("simulate-only run requested Java")
				}
				return s.env, nil
			}
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				switch {
				case c.Args[1] == "run" && slices.Contains(c.Args, "--invariants"):
					return checker.Output{Text: simOK}
				case c.Args[1] == "run" && slices.Contains(c.Args, "--witnesses"):
					return checker.Output{Text: simOK + "reached was observed in 1 trace(s) out of 30 explored (3.33%)\n"}
				case c.Args[1] == "run" && slices.Contains(c.Args, "--invariant=expected"):
					return checker.Output{Text: "[violation] Found an issue (2ms).\n  ❌ expected\n", Code: 1}
				default:
					t.Fatalf("unexpected checker: %v", c.Args)
					return checker.Output{}
				}
			}
			run(t, s.Runner, models, options, 0)
			var ended []string
			for _, e := range reportEvents(t, path) {
				if e.Test != "" && (e.Action == "pass" || e.Action == "fail" || e.Action == "skip") {
					ended = append(ended, e.Test+":"+e.Action)
				}
			}
			if want := []string{"mutex:pass", "reached:pass", "expected:pass"}; !slices.Equal(ended, want) {
				t.Fatalf("property end events = %v, want %v", ended, want)
			}
		})
	}
}

func TestCompletedSampleUsesItsTimeInEveryOutput(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "expected", Kind: "violate"}, {Name: "reached", Kind: "witness"}}
	s.results.Models = append(s.results.Models, selected(*m, "simulate"))
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if slices.Contains(c.Args, "--witnesses") {
			return checker.Output{Text: "[warning] No violation found, but no trace reached reached (2ms).\n", Elapsed: new(30 * time.Millisecond)}
		}
		return checker.Output{Text: simOK, Elapsed: new(200 * time.Millisecond)}
	}
	s.runSearchForTest(t, *m, []string{"simulate"})
	for i, want := range []string{"completed=yes; time=0.2s]", "completed=yes; time=0.0s]"} {
		if r := s.results.Rows[i]; !strings.Contains(r.Line(), want) || !r.Verdict.Searched {
			t.Fatal(r)
		}
	}
	path := filepath.Join(t.TempDir(), "events.json")
	if err := s.results.Write(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"completed=yes; time=0.2s]", "completed=yes; time=0.0s]", `"Elapsed":0.23`} {
		if !strings.Contains(string(data), text) {
			t.Fatal(string(data))
		}
	}
	for _, text := range []string{"simulate (violate samples=100 steps=12 threads=1): 0.2s", "simulate (witness samples=100 steps=12 threads=1): 0.0s"} {
		if !strings.Contains(s.results.Summary(), text) {
			t.Fatal(s.results.Summary())
		}
	}
}

func TestOnlySameEntrySimulationBacksTLC(t *testing.T) {
	for _, tc := range []struct {
		main, module string
		backed       bool
	}{
		{"./model.qnt", "", true},
		{"alternate.qnt", "", false},
		{"", "other", false},
	} {
		s, m := searchFixture(t)
		m.Properties = []manifest.Property{{Name: "reached", Kind: "witness"}}
		bounds := m.Depths["ci"].Exhaustive
		bounds.Main, bounds.Module = tc.main, tc.module
		verified := false
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			if c.Args[1] == "verify" {
				verified = true
				return checker.Output{Text: tlcWitness, Code: 1}
			}
			return checker.Output{Text: simOK + "reached was observed in 1 trace(s) out of 30 explored (3.33%)\n"}
		}
		s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
		if verified == tc.backed || s.results.ExitCode() != 0 {
			t.Fatalf("entry %+v: verify=%t rows=%v", tc, verified, s.results.Rows)
		}
	}
}

func TestInterruptedWitnessTLCRequiresResultFromItsOwnEntry(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "reached", Kind: "witness"}, {Name: "missed", Kind: "witness"}}
	m.Depths["ci"].Exhaustive.Module = "other"
	t.Setenv("MODELS_JAVA", "1")
	s.env["APALACHE_VERSION"], s.env["JAVA_HOME"] = "0.62.4", "/jre"
	s.Tools = func(context.Context, string, bool, io.Writer) (map[string]string, error) { return s.env, nil }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls []string
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		flag := strings.Join(c.Args[slices.Index(c.Args, "--main")+2:], " ")
		calls = append(calls, c.Args[1]+" "+flag)
		switch calls[len(calls)-1] {
		case "run --invariants mutex":
			return checker.Output{Text: simOK}
		case "run --no-invariant --witnesses reached missed":
			return checker.Output{Text: simOK + "reached was observed in 1 trace(s) out of 30 explored (3.33%)\n"}
		case "verify --invariants mutex":
			return checker.Output{Text: tlcOK}
		case "verify --no-invariant --observation=reached":
			cancel()
			return checker.Output{Code: -1, Problem: "interrupted"}
		default:
			t.Fatalf("unexpected checker: %v", c.Args)
			return checker.Output{}
		}
	}
	path := filepath.Join(s.work, "report.jsonl")
	status, err := s.Run(ctx, []selection.Model{selected(*m, "simulate", "exhaustive")}, Options{Depth: "ci", Report: path})
	if status != 1 || err != nil || len(calls) != 4 {
		t.Fatalf("status=%d, err=%v, calls=%v", status, err, calls)
	}
	var ended []string
	for _, e := range reportEvents(t, path) {
		if e.Action == "pass" || e.Action == "fail" {
			ended = append(ended, e.Test+":"+e.Action)
		}
	}
	if !slices.Equal(ended, []string{"mutex:pass", ":fail"}) {
		t.Fatalf("end events = %v, want a completed hold and a failed package", ended)
	}
}

func TestQuintFaultPatchingCodeCopiesAllCode(t *testing.T) {
	s, m := searchFixture(t)
	m.Code = []string{"code/changed.go", "code/other.go"}
	f := faultPatch(t, s, "planted", "code/changed.go", "baseline", "changed")
	f.Violates = "mutex"
	m.Faults = []manifest.Fault{f}
	file(t, s.Root, "code/other.go", "unchanged")
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		code := filepath.Join(c.Dir, "..", "code")
		if !manifest.RegularFile(filepath.Join(code, "changed.go")) {
			if manifest.RegularFile(filepath.Join(code, "other.go")) {
				t.Error("baseline should not copy code")
			}
			return checker.Output{Text: simOK}
		}
		if patched, err := os.ReadFile(filepath.Join(code, "changed.go")); err != nil || string(patched) != "changed\n" || !manifest.RegularFile(filepath.Join(code, "other.go")) {
			t.Errorf("fault tree code: %q, %v", patched, err)
		}
		return checker.Output{Text: "[violation] Found an issue (2ms).\n  ❌ mutex\n", Code: 1}
	}
	s.runSearchForTest(t, *m, []string{"simulate"})
	if len(s.results.Rows) != 2 || s.results.ExitCode() != 0 || !strings.Contains(s.results.Rows[1].Line(), "caught: mutex was violated") {
		t.Fatal(s.results.Rows)
	}
}
