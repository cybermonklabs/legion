package runner

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

const simOK = "[ok] No violation found (3ms).\nChecked invariants: mutex\n"

// TLC's own output: the exhaustive stage runs TLC itself, so none of quint's summary lines appear.
const tlcOK = "Model checking completed. No error has been found.\n9 states generated, 5 distinct states found, 0 states left on queue.\n"
const tlcBad = "Error: Invariant q_inv is violated.\nError: The behavior up to this point is:\nState 1: <Initial predicate>\n"
const tlcWitness = "Error: Invariant q_noObservation0 is violated.\n"

// A transpiled entry, as `quint compile --target=tlaplus` prints it.
const transpiled = "---- MODULE model ----\nEXTENDS Integers\n====\n"

func isTranspile(c checker.Command) bool { return len(c.Args) > 1 && c.Args[1] == "compile" }
func isTLC(c checker.Command) bool       { return slices.Contains(c.Args, "tlc2.TLC") }

// timedOut is what Capture returns for a command its own timeout stopped: the problem it writes
// and the timeout it records.
func timedOut(c checker.Command) checker.Output {
	return checker.Output{Code: -1, Problem: checker.TimedOutAfter(c.Timeout), Timeout: c.Timeout, Elapsed: new(c.Timeout)}
}

// tlcCheckOf reads back the operator a TLC run checks, as "<operator> == <body>".
func tlcCheckOf(t *testing.T, c checker.Command) string {
	t.Helper()
	data, err := os.ReadFile(c.Args[len(c.Args)-1])
	if err != nil {
		t.Fatalf("wrapper module: %v", err)
	}
	for line := range strings.Lines(string(data)) {
		if strings.Contains(line, " == ") {
			return strings.TrimSpace(line)
		}
	}
	t.Fatalf("no operator in %s", data)
	return ""
}

// tlcModuleOf reads back the transpiled module a TLC run extends.
func tlcModuleOf(t *testing.T, c checker.Command) string {
	t.Helper()
	data, err := os.ReadFile(c.Args[len(c.Args)-1])
	if err != nil {
		t.Fatalf("wrapper module: %v", err)
	}
	for line := range strings.Lines(string(data)) {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "EXTENDS "); ok {
			return name
		}
	}
	t.Fatalf("no EXTENDS in %s", data)
	return ""
}

// tlcConfigOf reads back the config TLC was given beside its main file.
func tlcConfigOf(t *testing.T, c checker.Command) string {
	t.Helper()
	data, err := os.ReadFile(strings.TrimSuffix(c.Args[len(c.Args)-1], ".tla") + ".cfg")
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	return string(data)
}

// transpiledFrom answers a transpile with a module that carries its tree's model text, so that a
// TLC run on it can be traced back to the tree, patched or not, that it checks.
func transpiledFrom(t *testing.T, c checker.Command) checker.Output {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(c.Dir, "model.qnt"))
	if err != nil {
		t.Fatalf("model file: %v", err)
	}
	module := c.Args[slices.Index(c.Args, "--main")+1]
	return checker.Output{Text: "---- MODULE " + module + " ----\n\\* source: " + strings.TrimSpace(string(data)) + "\n====\n"}
}

// tlcSourceOf reads back the model text of the tree a TLC run checks.
func tlcSourceOf(t *testing.T, c checker.Command) string {
	t.Helper()
	main := c.Args[len(c.Args)-1]
	data, err := os.ReadFile(filepath.Join(filepath.Dir(main), tlcModuleOf(t, c)+".tla"))
	if err != nil {
		t.Fatalf("transpiled module: %v", err)
	}
	for line := range strings.Lines(string(data)) {
		if source, ok := strings.CutPrefix(strings.TrimSpace(line), "\\* source: "); ok {
			return source
		}
	}
	return ""
}

// checkText renders what a command checks: a TLC run names it in its wrapper module, every other
// checker on its command line.
func checkText(t *testing.T, c checker.Command) string {
	t.Helper()
	if isTLC(c) {
		return tlcCheckOf(t, c)
	}
	return strings.Join(c.Args, " ")
}

// describe renders a search command as "<checker> <module> <what it checks>": a simulation by its
// flags, a TLC run by the operator its wrapper module defines, a transpile by its module alone.
func describe(t *testing.T, c checker.Command) string {
	t.Helper()
	switch {
	case isTLC(c):
		return "tlc " + tlcModuleOf(t, c) + " " + tlcCheckOf(t, c)
	case isTranspile(c):
		return "compile " + c.Args[slices.Index(c.Args, "--main")+1]
	}
	at := slices.Index(c.Args, "--main")
	return c.Args[1] + " " + c.Args[at+1] + " " + strings.Join(c.Args[at+2:], " ")
}

// sourceOf is the model text a check reads: its tree's file for a simulation, the transpiled
// module's source for a TLC run.
func sourceOf(t *testing.T, c checker.Command) string {
	t.Helper()
	if isTLC(c) {
		return tlcSourceOf(t, c)
	}
	data, err := os.ReadFile(filepath.Join(c.Dir, "model.qnt"))
	if err != nil {
		t.Fatalf("model file: %v", err)
	}
	return strings.TrimSpace(string(data))
}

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

func TestWitnessShardsRequireAllSamplesAndUnionOfWitnesses(t *testing.T) {
	for _, tc := range []struct {
		name, second string
		code         int
		want         string
	}{
		{"complete", "second was observed in 1 trace(s) out of 50 explored\n", 0, verdict.Pass},
		{"missing", "second was observed in 0 trace(s) out of 50 explored\n", 0, verdict.Fail},
		{"unstaged-miss", "second was observed in 0 trace(s) out of 50 explored\n", 0, verdict.NotRun},
		{"short", "second was observed in 1 trace(s) out of 49 explored\n", 0, verdict.NoResult},
		{"unreported-count", "", 0, verdict.NoResult},
		{"checker-failed", "second was observed in 1 trace(s) out of 50 explored\n", 2, verdict.NoResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			s.options.Jobs = 2
			m.Depths["ci"].Simulate.WitnessShards = 2
			m.Properties = []manifest.Property{
				{Name: "first", Kind: "witness", Stage: "simulate"},
				{Name: "second", Kind: "witness", Stage: "simulate"},
			}
			if tc.name == "unstaged-miss" {
				m.Properties[1].Stage = ""
			}
			var counts sync.Map
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if !slices.Contains(c.Args, "--witnesses") {
					t.Errorf("unexpected check: %v", c.Args)
					return checker.Output{Code: -1}
				}
				if !slices.Contains(c.Args, "--max-samples=50") {
					t.Errorf("each shard must request exactly 50 samples: %v", c.Args)
				}
				for _, seed := range []string{"--seed=0x51a7", "--seed=0x100000051a7"} {
					if slices.Contains(c.Args, seed) {
						if _, repeated := counts.LoadOrStore(seed, true); repeated {
							t.Errorf("repeated seed %s", seed)
						}
						if seed == "--seed=0x51a7" {
							return checker.Output{Text: simOK + "first was observed in 1 trace(s) out of 50 explored\n"}
						}
						return checker.Output{Text: simOK + tc.second, Code: tc.code}
					}
				}
				t.Errorf("unknown shard seed: %v", c.Args)
				return checker.Output{Code: -1}
			}
			s.runSearchForTest(t, *m, []string{"simulate"})
			if len(s.results.Rows) != 2 || s.results.Rows[1].Verdict.Status != tc.want {
				t.Fatalf("shard rows = %+v, second witness want %s", s.results.Rows, tc.want)
			}
			if tc.want == verdict.Pass {
				for _, row := range s.results.Rows {
					if row.Verdict.Status != verdict.Pass ||
						row.Verdict.Exploration.Explored == nil || *row.Verdict.Exploration.Explored != 100 {
						t.Fatalf("aggregate witness must report 100 samples: %+v", row)
					}
				}
			}
		})
	}
}

func TestWitnessShardsKeepInvariantViolations(t *testing.T) {
	s, m := searchFixture(t)
	s.slots = newSlots(2)
	bounds := *m.Depths["ci"].Simulate
	bounds.WitnessShards = 2
	q, err := s.newSearch(t.Context(), *m, "simulate", bounds)
	if err != nil {
		t.Fatal(err)
	}
	q.inductive = []manifest.Property{{Name: "mutex", Kind: "hold", Stage: "inductive"}}
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		i := slices.Index(c.Args, "--invariants")
		if i < 0 || i+1 >= len(c.Args) || c.Args[i+1] != "mutex" {
			t.Errorf("shard does not check the inductive invariant: %v", c.Args)
		}
		if slices.Contains(c.Args, "--seed=0x100000051a7") {
			return checker.Output{Text: "[violation] Found an issue (3ms).\n  ❌ mutex\n", Code: 1}
		}
		return checker.Output{Text: simOK + "seen was observed in 1 trace(s) out of 50 explored\n"}
	}
	rows := q.witnessBatch(t.Context(), s.Root, []manifest.Property{{Name: "seen", Kind: "witness"}}).rows
	if len(rows) != 2 || rows[0].Property != "mutex" || rows[0].Verdict.Status != verdict.Fail ||
		!rows[0].Verdict.Counterexample || rows[0].Seed != "0x100000051a7" || rows[1].Verdict.Status != verdict.NoResult {
		t.Fatalf("witness batch hid a shard's invariant violation: %+v", rows)
	}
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
		if isTranspile(c) {
			return transpiledFrom(t, c)
		}
		if isTLC(c) {
			op := tlcCheckOf(t, c)
			switch {
			case strings.HasPrefix(op, "q_noObservation0 =="):
				return checker.Output{Text: tlcWitness, Code: 1}
			case op == "q_inv == expected", tlcSourceOf(t, c) == "fault":
				return checker.Output{Text: tlcBad, Code: 1}
			}
			return checker.Output{Text: tlcOK}
		}
		if slices.Contains(c.Args, "--no-invariant") {
			return checker.Output{Text: "[not observed] No trace reached reached (5ms).\n", Code: 1}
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

// searchStages runs a model's simulate and exhaustive stages side by side, as quintChecks does.
func (s *session) searchStages(ctx context.Context, m selection.Model, d manifest.Depth) error {
	st, err := s.quintSearch(ctx, m, d)
	if err != nil || st == nil {
		return err
	}
	defer s.removeTree(st.tree)
	return s.overlap(func(c *session) error { return st.simulate(ctx, c) }, func(c *session) error { return st.exhaustiveStage(ctx, c) })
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
		if isTLC(c) {
			if source := tlcSourceOf(t, c); source != "module main {}" {
				t.Errorf("TLC ran on %q", source)
			}
			return checker.Output{Text: tlcOK}
		}
		data, err := os.ReadFile(filepath.Join(c.Dir, "model.qnt"))
		if err != nil || string(data) != "module main {}\n" {
			t.Errorf("%q %v", data, err)
		}
		if isTranspile(c) {
			return transpiledFrom(t, c)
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
		if isTranspile(c) {
			return transpiledFrom(t, c)
		}
		op := tlcCheckOf(t, c)
		calls = append(calls, op+" "+c.Timeout.String())
		if want := "-Xmx2G"; !slices.Contains(c.Args, want) || !slices.Contains(c.Args, "-workers") || c.Args[slices.Index(c.Args, "-workers")+1] != "1" {
			t.Errorf("bad TLC command: %v", c.Args)
		}
		switch op {
		case "q_inv == first /\\ second", "q_inv == second", "q_inv == expected":
			return checker.Output{Text: tlcBad, Code: 1}
		case "q_inv == first":
			if c.Timeout == 5*time.Second {
				return checker.Output{Text: tlcBad, Code: 1}
			}
		case "q_noObservation0 == ~reached":
			return checker.Output{Text: tlcWitness, Code: 1}
		}
		return checker.Output{Text: tlcOK}
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	// The two reruns share the hold bound the combined run left, here all of it.
	want := []string{"q_inv == first /\\ second 1s", "q_inv == expected 2s", "q_temporalProps == live 3s", "q_noObservation0 == ~reached 4s", "q_inv == first 500ms", "q_inv == second 500ms", "q_inv == first 5s"}
	if !slices.Equal(calls, want) {
		t.Fatalf("got %v, want %v", calls, want)
	}
	for i, status := range []string{verdict.Pass, verdict.Fail, verdict.Pass, verdict.Pass, verdict.Pass, verdict.Pass} {
		if r := s.results.Rows[i]; r.Verdict.Status != status {
			t.Fatal(r)
		}
	}
}

func TestTLCUsesAPerRunBoundWhereNamedAndTheKindBoundElsewhere(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "first", Kind: "hold"}, {Name: "expected", Kind: "violate", Timeout: "9s"},
		{Name: "live", Kind: "hold", Temporal: true, Timeout: "8s"}, {Name: "reached", Kind: "witness"}}
	m.Depths["ci"].Exhaustive.Timeouts = map[string]string{"hold": "1s", "violate": "2s", "temporal": "3s", "witness": "4s", "fault": "5s"}
	f := faultPatch(t, s, "fault", "model/model.qnt", "before", "after")
	f.Violates, f.Timeout = "first", "7s"
	m.Faults = []manifest.Fault{f}
	var calls []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if isTranspile(c) {
			return transpiledFrom(t, c)
		}
		op := tlcCheckOf(t, c)
		calls = append(calls, op+" "+c.Timeout.String())
		switch op {
		case "q_inv == expected":
			return checker.Output{Text: tlcBad, Code: 1}
		case "q_noObservation0 == ~reached":
			return checker.Output{Text: tlcWitness, Code: 1}
		case "q_inv == first":
			if c.Timeout == 7*time.Second {
				return checker.Output{Text: tlcBad, Code: 1}
			}
		}
		return checker.Output{Text: tlcOK}
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	want := []string{"q_inv == first 1s", "q_inv == expected 9s", "q_temporalProps == live 8s", "q_noObservation0 == ~reached 4s", "q_inv == first 7s"}
	if !slices.Equal(calls, want) {
		t.Fatalf("got %v, want %v", calls, want)
	}
	bounds := make(map[string]string, len(s.results.Rows))
	for _, row := range s.results.Rows {
		if row.Verdict.Status != verdict.Pass {
			t.Fatalf("row: %s", row.Line())
		}
		bounds[row.Property+" "+row.Fault] = row.Bounds
	}
	for key, want := range map[string]string{"first ": "timeout=1s", "expected ": "timeout=9s", "live ": "timeout=8s", "reached ": "timeout=4s", "first fault": "timeout=7s"} {
		if !strings.Contains(bounds[key], want) {
			t.Fatalf("%q bounds %q, want %s", key, bounds[key], want)
		}
	}
}

// The fit rule and the Job deadline count one hold run, so the holds that a combined violation
// leaves undecided rerun within what the combined TLC run left of the hold bound, evenly shared,
// whatever the transpile took.
func TestTLCHoldRerunsShareWhatTheCombinedRunLeftOfTheHoldBound(t *testing.T) {
	for _, tc := range []struct {
		name     string
		combined time.Duration
		calls    []string
		rows     []string
	}{
		{"share", 400 * time.Millisecond,
			[]string{"q_inv == first /\\ second /\\ third 1s", "q_inv == first 200ms", "q_inv == second 200ms", "q_inv == third 200ms"},
			[]string{"first PASS no violation of first found timeout=200ms", "second FAIL second was violated timeout=200ms",
				"third NORESULT after a combined hold violation, timed out after 0.2s timeout=200ms"}},
		{"none left", time.Second,
			[]string{"q_inv == first /\\ second /\\ third 1s"},
			[]string{"first NORESULT after a combined hold violation, no time was left of the hold bound timeout=0s",
				"second NORESULT after a combined hold violation, no time was left of the hold bound timeout=0s",
				"third NORESULT after a combined hold violation, no time was left of the hold bound timeout=0s"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			m.Properties = []manifest.Property{{Name: "first", Kind: "hold"}, {Name: "second", Kind: "hold"}, {Name: "third", Kind: "hold"}}
			m.Depths["ci"].Exhaustive.Timeouts["hold"] = "1s"
			var calls []string
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if c.Args[0] == "git" {
					return checker.Capture(ctx, c)
				}
				if isTranspile(c) {
					out := transpiledFrom(t, c)
					out.Elapsed = new(time.Minute) // Not part of the hold bound.
					return out
				}
				op := tlcCheckOf(t, c)
				calls = append(calls, op+" "+c.Timeout.String())
				switch op {
				case "q_inv == first /\\ second /\\ third":
					return checker.Output{Text: tlcBad, Code: 12, Elapsed: new(tc.combined)}
				case "q_inv == second":
					return checker.Output{Text: tlcBad, Code: 12, Elapsed: new(c.Timeout / 2)}
				case "q_inv == third":
					return timedOut(c)
				}
				return checker.Output{Text: tlcOK, Elapsed: new(c.Timeout / 2)}
			}
			s.runSearchForTest(t, *m, []string{"exhaustive"})
			var rows []string
			for _, row := range s.results.Rows {
				_, bound, _ := strings.Cut(row.Bounds, " timeout=")
				bound, _, _ = strings.Cut(bound, " ")
				rows = append(rows, row.Property+" "+row.Verdict.Status+" "+row.Verdict.Detail+" timeout="+bound)
			}
			if !slices.Equal(calls, tc.calls) || !slices.Equal(rows, tc.rows) {
				t.Fatalf("calls %q, want %q\nrows %q, want %q", calls, tc.calls, rows, tc.rows)
			}
		})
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
	for i, want := range []string{"completed=yes; samples=100; time=0.2s]", "completed=yes; samples=100; time=0.0s]"} {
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
	for _, text := range []string{"completed=yes; samples=100; time=0.2s]", "completed=yes; samples=100; time=0.0s]", `"Elapsed":0.23`} {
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
			if isTranspile(c) {
				return checker.Output{Text: transpiled}
			}
			if isTLC(c) {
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

// The simulate and exhaustive stages run side by side, so the simulation may or may not have run when
// the interrupt lands; either way a witness that another entry's simulation reached ends with no pass.
func TestInterruptedWitnessTLCRequiresResultFromItsOwnEntry(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "reached", Kind: "witness"}, {Name: "missed", Kind: "witness"}}
	m.Depths["ci"].Exhaustive.Module = "other"
	t.Setenv("MODELS_JAVA", "1")
	s.env["APALACHE_VERSION"], s.env["JAVA_HOME"] = "0.62.4", "/jre"
	s.Tools = func(context.Context, string, bool, io.Writer) (map[string]string, error) { return s.env, nil }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var mu sync.Mutex
	var calls []string
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if isTranspile(c) {
			return checker.Output{Text: transpiled}
		}
		call := describe(t, c)
		mu.Lock()
		calls = append(calls, call)
		mu.Unlock()
		switch call {
		case "run main --invariants mutex":
			return checker.Output{Text: simOK}
		case "run main --no-invariant --witnesses reached missed":
			return checker.Output{Text: simOK + "reached was observed in 1 trace(s) out of 30 explored (3.33%)\n"}
		case "tlc other q_inv == mutex":
			return checker.Output{Text: tlcOK}
		case "tlc other q_noObservation0 == ~reached":
			cancel()
			return checker.Output{Code: -1, Problem: "interrupted"}
		default:
			t.Errorf("unexpected checker: %v", c.Args)
			return checker.Output{}
		}
	}
	path := filepath.Join(s.work, "report.jsonl")
	// One slot: TLC runs the hold, then the reached witness, whose interrupt leaves the missed one unstarted.
	status, err := s.Run(ctx, []selection.Model{selected(*m, "simulate", "exhaustive")}, Options{Depth: "ci", Report: path, Jobs: 1})
	tlc := slices.DeleteFunc(slices.Clone(calls), func(call string) bool { return !strings.HasPrefix(call, "tlc ") })
	if status != 1 || err != nil || !slices.Equal(tlc, []string{"tlc other q_inv == mutex", "tlc other q_noObservation0 == ~reached"}) {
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
