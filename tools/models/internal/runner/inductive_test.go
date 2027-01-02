package runner

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

const (
	indPhases = "> [1/3] Checking whether the inductive invariant 'strong' holds in the initial state(s) defined by 'init'...\n" +
		"> [2/3] Checking whether 'step' preserves the inductive invariant 'strong'...\n"
	indOK   = indPhases + "> [3/3] Checking whether the inductive invariant 'strong' implies 'proved'...\n[ok] No violation found (10ms).\n"
	indStep = indPhases + "An example execution:\n\n[State 0]\n{ holders: Set() }\n\n[violation] Found an issue (10ms).\nerror: found a counterexample\n"
)

func isVerify(c checker.Command) bool { return len(c.Args) > 1 && c.Args[1] == "verify" }

func inductiveFixture(t *testing.T) (*session, *manifest.Model, *fakeServers) {
	t.Helper()
	s, m := searchFixture(t)
	servers := withFakeServers(t, s)
	s.env["QUINT_HOME"] = "/quint-home"
	f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
	f.Violates = "proved"
	m.Faults = []manifest.Fault{f}
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "reached", Kind: "witness"}, {Name: "proved", Kind: "hold", Stage: "inductive"}}
	ci := m.Depths["ci"]
	ci.Inductive = &manifest.Inductive{Invariant: "strong", Timeout: "1800s", Heap: "3G", Faults: true}
	m.Depths["ci"] = ci
	return s, m, servers
}

type answers struct {
	base, patched          string
	simCatches, tlcCatches bool
	witness                string
}

func (a answers) capture(t *testing.T) checker.Run {
	t.Helper()
	return func(ctx context.Context, c checker.Command) checker.Output {
		switch {
		case c.Args[0] == "git":
			return checker.Capture(ctx, c)
		case isTranspile(c):
			return transpiledFrom(t, c)
		case isTLC(c):
			op := tlcCheckOf(t, c)
			switch {
			case strings.HasPrefix(op, "q_noObservation0 =="):
				return checker.Output{Text: tlcWitness, Code: 1, Elapsed: new(time.Second)}
			case a.tlcCatches && tlcSourceOf(t, c) == "fault":
				return checker.Output{Text: tlcBad, Code: 1, Elapsed: new(time.Second)}
			}
			return checker.Output{Text: tlcOK, Elapsed: new(time.Second)}
		}
		source := sourceOf(t, c)
		switch {
		case isVerify(c):
			text := a.base
			if source != "baseline" {
				text = a.patched
			}
			code := 0
			if strings.Contains(text, "[violation]") {
				code = 1
			}
			return checker.Output{Text: text, Code: code, Elapsed: new(time.Second)}
		case c.Args[1] == "test":
			if source == "fault" {
				return checker.Output{Text: "\n  tests\n    1) lockTest failed after 1 test(s)\n\n  1 failed\n", Code: 1, Elapsed: new(time.Second)}
			}
			return checker.Output{Text: "  1 passing (2ms)\n", Elapsed: new(time.Second)}
		case slices.Contains(c.Args, "--witnesses"):
			return checker.Output{Text: cmpOr(a.witness, "[ok] No violation found (3ms).\nreached was observed in 1 trace(s) out of 100 explored\n"), Code: codeOf(a.witness), Elapsed: new(time.Second)}
		case a.simCatches && source == "fault" && slices.Contains(c.Args, "--invariant=proved"):
			return checker.Output{Text: "[violation] Found an issue (2ms).\n  ❌ proved\n", Code: 1, Elapsed: new(time.Second)}
		}
		return checker.Output{Text: simOK, Elapsed: new(time.Second)}
	}
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func codeOf(text string) int {
	if strings.Contains(text, "[violation]") {
		return 1
	}
	return 0
}

func rowsOf(rows []report.Row) []string {
	var out []string
	for _, row := range rows {
		out = append(out, strings.Join(strings.Fields(row.Property+" "+row.Fault+" "+row.Stage+" "+row.Verdict.Status), " "))
	}
	return out
}

func rowFor(t *testing.T, rows []report.Row, property, fault, stage string) report.Row {
	t.Helper()
	for _, row := range rows {
		if row.Property == property && row.Fault == fault && row.Stage == stage {
			return row
		}
	}
	t.Fatalf("no row for %s %s %s in %q", property, fault, stage, rowsOf(rows))
	return report.Row{}
}

// Each inductive check starts an Apalache server of its own once it holds its slot, at the
// inductive heap, and stops it when it ends; the run's transpiles share the one server at the
// transpile heap. The inductive checks run one at a time, even where --jobs leaves room for more.
func TestInductiveServerPerCheck(t *testing.T) {
	s, m, servers := inductiveFixture(t)
	s.options.Jobs = 4
	inductiveArgs := "-Xmx3G -Xss16m " + statisticsOptInDomain
	transpileArgs := fmt.Sprintf("-Xmx%dg -Xss16m %s", manifest.TranspileHeapGiB, statisticsOptInDomain)
	inner := answers{base: indOK, patched: indStep, tlcCatches: true}.capture(t)
	var mu sync.Mutex
	running, verifies := 0, 0
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if !isVerify(c) {
			return inner(ctx, c)
		}
		mu.Lock()
		running++
		verifies++
		if running > 1 {
			t.Errorf("two inductive checks ran at once")
		}
		servers.mu.Lock()
		var own []*fakeServer
		for i, server := range servers.servers {
			if servers.commands[i].Env["JVM_ARGS"] != inductiveArgs {
				continue
			}
			if !server.wasStopped() {
				own = append(own, server)
			}
		}
		servers.mu.Unlock()
		if len(own) != 1 || endpointOf(c) != strconv.Itoa(own[0].port) {
			t.Errorf("verify %v ran beside inductive servers %v not stopped; want its own alone", c.Args, own)
		}
		mu.Unlock()
		out := inner(ctx, c)
		mu.Lock()
		running--
		mu.Unlock()
		return out
	}
	s.runSearchForTest(t, *m, []string{"inductive", "exhaustive"})
	heaps := map[string]int{}
	for i, c := range servers.commands {
		heaps[c.Env["JVM_ARGS"]]++
		if c.Env["JVM_ARGS"] == inductiveArgs && !servers.servers[i].wasStopped() {
			t.Errorf("the inductive check's server %d was left running", servers.servers[i].pid)
		}
	}
	if want := map[string]int{transpileArgs: 1, inductiveArgs: 2}; verifies != 2 || len(servers.commands) != 3 || !maps.Equal(heaps, want) {
		t.Fatalf("%d verify checks started servers at heaps %v, want 2 checks and %v", verifies, heaps, want)
	}
	if row := rowFor(t, s.results.Rows, "proved", "", "inductive"); row.Verdict.Status != verdict.Pass {
		t.Fatalf("baseline row = %+v", row)
	}
}

func TestInductiveFaultRows(t *testing.T) {
	for _, tc := range []struct {
		name, patched, status, detail string
	}{
		{"the patched check passes", indOK, verdict.Fail, "the inductive check did not notice the fault"},
		{"the patched check fails", indStep, verdict.Pass, "caught: strong is not inductive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := inductiveFixture(t)
			s.options.Report = filepath.Join(t.TempDir(), "report.jsonl")
			s.Capture = answers{base: indOK, patched: tc.patched}.capture(t)
			s.runSearchForTest(t, *m, []string{"inductive"})
			row := rowFor(t, s.results.Rows, "proved", "planted", "inductive")
			if row.Verdict.Status != tc.status || !strings.HasPrefix(row.Verdict.Detail, tc.detail) {
				t.Fatalf("fault row = %+v", row)
			}
			saved := filepath.Join(filepath.Dir(s.options.Report), "inductive-fixture-planted.out")
			if data, err := os.ReadFile(saved); err != nil || string(data) != tc.patched {
				t.Fatalf("saved output %s: %q, %v", saved, data, err)
			}
			if tc.status == verdict.Fail && !strings.HasSuffix(row.Verdict.Detail, saved) {
				t.Fatalf("FAIL detail %q does not end with %s", row.Verdict.Detail, saved)
			}
		})
	}
	t.Run("faults false gives no row", func(t *testing.T) {
		s, m, _ := inductiveFixture(t)
		m.Depths["ci"].Inductive.Faults = false
		var verifies int
		inner := answers{base: indOK, patched: indStep}.capture(t)
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			if isVerify(c) {
				verifies++
			}
			return inner(ctx, c)
		}
		s.runSearchForTest(t, *m, []string{"inductive", "simulate"})
		for _, row := range s.results.Rows {
			if row.Stage == "inductive" && row.Fault != "" {
				t.Fatalf("an inductive fault row with faults false: %+v", row)
			}
		}
		if verifies != 1 {
			t.Fatalf("%d verify checks, want the baseline's alone", verifies)
		}
	})
	t.Run("a test fault gets its test row and this row", func(t *testing.T) {
		s, m, _ := inductiveFixture(t)
		file(t, s.Root, "model/tests.qnt", "module tests {\n  run lockTest = true\n}\n")
		m.Quint.Tests = []string{"tests.qnt"}
		m.Faults[0].Tests = []string{"lockTest"}
		s.Capture = answers{base: indOK, patched: indStep}.capture(t)
		s.runSearchForTest(t, *m, []string{"test", "inductive", "simulate"})
		if got, want := rowsOf(s.results.Rows), []string{
			"test PASS", "proved planted test PASS", "proved inductive PASS", "proved planted inductive PASS", "mutex simulate PASS", "reached simulate PASS",
		}; !slices.Equal(got, want) {
			t.Fatalf("rows %q, want %q", got, want)
		}
	})
	t.Run("one at a time in the inductive lane, after the baseline", func(t *testing.T) {
		s, m, _ := inductiveFixture(t)
		s.options.Jobs = 4
		second := faultPatch(t, s, "second", "model/model.qnt", "baseline", "second")
		second.Violates = "proved"
		m.Faults = append(m.Faults, second)
		inner := answers{base: indOK, patched: indStep}.capture(t)
		var mu sync.Mutex
		var order []string
		running := 0
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			if !isVerify(c) {
				return inner(ctx, c)
			}
			mu.Lock()
			running++
			order = append(order, sourceOf(t, c))
			if running > 1 {
				t.Errorf("two inductive checks ran at once")
			}
			mu.Unlock()
			defer func() { mu.Lock(); running--; mu.Unlock() }()
			return inner(ctx, c)
		}
		s.runSearchForTest(t, *m, []string{"inductive"})
		if want := []string{"baseline", "fault", "second"}; !slices.Equal(order, want) {
			t.Fatalf("verify checks on %q, want %q", order, want)
		}
		if got, want := rowsOf(s.results.Rows), []string{"proved inductive PASS", "proved planted inductive PASS", "proved second inductive PASS"}; !slices.Equal(got, want) {
			t.Fatalf("rows %q, want %q", got, want)
		}
	})
}

// A fault of an inductive hold is searched once its inductive row is in, which is its base: a
// clean witness run gives the hold no simulate row, and the proof's pass starts the search.
func TestInductiveFaultGate(t *testing.T) {
	for _, tc := range []struct {
		name, base, status, detail string
		searched                   bool
	}{
		{"proved", indOK, verdict.Pass, "caught: proved was violated", true},
		{"not proved", indStep, verdict.NoResult, "unpatched property did not pass", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := inductiveFixture(t)
			m.Depths["ci"].Inductive.Faults = false
			inner := answers{base: tc.base, patched: indStep, simCatches: true}.capture(t)
			searched := false
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if c.Args[0] != "git" && !isVerify(c) && slices.Contains(c.Args, "--invariant=proved") && sourceOf(t, c) == "fault" {
					searched = true
				}
				return inner(ctx, c)
			}
			s.runSearchForTest(t, *m, []string{"inductive", "simulate"})
			for _, row := range s.results.Rows {
				if row.Property == "proved" && row.Fault == "" && row.Stage == "simulate" {
					t.Fatalf("a clean witness run gave proved a row: %+v", row)
				}
			}
			row := rowFor(t, s.results.Rows, "proved", "planted", "simulate")
			if searched != tc.searched || row.Verdict.Status != tc.status || row.Verdict.Detail != tc.detail {
				t.Fatalf("searched %t, fault row %+v; want searched %t, %s %q", searched, row, tc.searched, tc.status, tc.detail)
			}
		})
	}
}

// At deep, a sampled catch ends an inductive hold's fault, as for a hold TLC would decide with the
// simulator; a sampled miss leaves the fault to TLC.
func TestInductiveFaultBacked(t *testing.T) {
	for _, tc := range []struct {
		name       string
		simCatches bool
		want       []string
	}{
		{"caught in simulate", true, []string{"proved planted inductive PASS", "proved planted simulate PASS"}},
		{"missed in simulate", false, []string{"proved planted inductive PASS", "proved planted simulate DEFERRED", "proved planted exhaustive PASS"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := inductiveFixture(t)
			s.options.Depth = "deep"
			deep := m.Depths["ci"]
			deep.Simulate = &manifest.Search{Samples: "100", Steps: "12"}
			m.Depths["deep"] = deep
			inner := answers{base: indOK, patched: indStep, simCatches: tc.simCatches, tlcCatches: true}.capture(t)
			faultTLC := 0
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if isTLC(c) && tlcSourceOf(t, c) == "fault" {
					faultTLC++
				}
				return inner(ctx, c)
			}
			s.runSearchForTest(t, *m, []string{"inductive", "simulate", "exhaustive"})
			var got []string
			for _, row := range rowsOf(s.results.Rows) {
				if strings.Contains(row, " planted ") {
					got = append(got, row)
				}
			}
			if wantTLC := len(tc.want) - 2; !slices.Equal(got, tc.want) || faultTLC != wantTLC {
				t.Fatalf("fault rows %q with %d TLC runs on the patched tree, want %q with %d", got, faultTLC, tc.want, wantTLC)
			}
		})
	}
}

// A build Job runs `run --stage exhaustive --jobs 1`. That run checks the inductive baseline too,
// which gates each TLC search of an inductive hold's fault, and none of the inductive fault rows; so
// each search runs to a verdict. The Job's --stage inductive is a stage run accepts.
func TestJobStageExhaustiveRunsFaultSearches(t *testing.T) {
	s, m, _ := inductiveFixture(t)
	escaped := faultPatch(t, s, "escaped", "model/model.qnt", "baseline", "unnoticed")
	escaped.Violates = "proved"
	m.Faults = append(m.Faults, escaped)
	inner := answers{base: indOK, patched: indStep, tlcCatches: true}.capture(t)
	var mu sync.Mutex
	var order []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		switch {
		case isVerify(c):
			mu.Lock()
			order = append(order, "verify "+sourceOf(t, c))
			mu.Unlock()
		case isTLC(c) && tlcSourceOf(t, c) != "baseline":
			mu.Lock()
			order = append(order, "tlc "+tlcSourceOf(t, c))
			mu.Unlock()
		}
		return inner(ctx, c)
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	if want := []string{"verify baseline", "tlc fault", "tlc unnoticed"}; !slices.Equal(order, want) {
		t.Fatalf("checks %q, want %q", order, want)
	}
	if got, want := rowsOf(s.results.Rows), []string{"proved inductive PASS", "mutex exhaustive PASS", "reached exhaustive PASS", "proved planted exhaustive PASS", "proved escaped exhaustive FAIL"}; !slices.Equal(got, want) {
		t.Fatalf("rows %q, want %q", got, want)
	}
	selected, err := selection.Select(t.Context(), "", []manifest.Model{*m}, selection.Options{Models: []string{"fixture"}, Stages: []string{"inductive"}, Depth: "ci", Jobs: 1}, nil, io.Discard)
	if err != nil || len(selected) != 1 || !slices.Equal(selected[0].Stages, []string{"inductive"}) {
		t.Fatalf("run --stage inductive selected %+v (%v)", selected, err)
	}
}

// The witness run checks the inductive holds again on Quint's evaluator: a violation fails the hold
// in simulate, with the trace, and a clean run gives it no row. A leg that runs the witnesses checks
// the inductive holds that another leg decides, as the witness run of the whole depth does, so a
// violation fails that leg.
func TestWitnessRunChecksInductiveHolds(t *testing.T) {
	const violation = "[violation] Found an issue (2ms).\n  ❌ proved\n"
	for _, tc := range []struct {
		name, witness, leg string
		want               []string
		status             int
	}{
		{"clean", "", "", []string{"mutex simulate PASS", "reached simulate PASS"}, 0},
		{"a violation", violation, "", []string{"mutex simulate PASS", "reached simulate NORESULT", "proved simulate FAIL"}, 1},
		{"the witnesses leg, clean", "", "witnesses", []string{"reached simulate PASS"}, 0},
		{"the witnesses leg, a violation", violation, "witnesses", []string{"reached simulate NORESULT", "proved simulate FAIL"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := inductiveFixture(t)
			m.Faults = nil
			inner := answers{base: indOK, witness: tc.witness}.capture(t)
			var witnessArgs []string
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if slices.Contains(c.Args, "--witnesses") {
					witnessArgs = c.Args
				}
				return inner(ctx, c)
			}
			if tc.leg == "" {
				s.runSearchForTest(t, *m, []string{"simulate"})
			} else {
				ci := m.Depths["ci"]
				ci.Legs = []manifest.Leg{
					{Name: "holds", Stages: []string{"typecheck", "simulate", "exhaustive", "inductive"}, Properties: []string{"mutex", "proved"}},
					{Name: "witnesses", Stages: []string{"simulate"}, Properties: []string{"reached"}},
				}
				m.Depths["ci"] = ci
				selected, err := selection.Select(t.Context(), "", []manifest.Model{*m}, selection.Options{Models: []string{m.ID}, Depth: "ci", Leg: tc.leg, Jobs: 1}, nil, io.Discard)
				if err != nil || len(selected) != 1 || !slices.Equal(selected[0].Stages, []string{"simulate"}) || len(selected[0].Properties) != 1 || selected[0].Properties[0].Name != "reached" {
					t.Fatalf("--leg %s selected %+v (%v), want the witness alone in simulate", tc.leg, selected, err)
				}
				s.model(t.Context(), selected[0], nil)
			}
			at := slices.Index(witnessArgs, "--invariants")
			if at < 0 || !slices.Equal(witnessArgs[at:at+4], []string{"--invariants", "proved", "--witnesses", "reached"}) || slices.Contains(witnessArgs, "--no-invariant") {
				t.Fatalf("witness run args %q, want --invariants proved --witnesses reached", witnessArgs)
			}
			if got := rowsOf(s.results.Rows); !slices.Equal(got, tc.want) {
				t.Fatalf("rows %q, want %q", got, tc.want)
			}
			if status := s.results.ExitCode(); status != tc.status {
				t.Fatalf("exit status %d, want %d: %q", status, tc.status, rowsOf(s.results.Rows))
			}
			if tc.witness != "" {
				if row := rowFor(t, s.results.Rows, "proved", "", "simulate"); row.Verdict.Detail != "proved was violated" || !strings.Contains(row.Verdict.Trace, "❌ proved") {
					t.Fatalf("hold row = %+v", row)
				}
			}
		})
	}
}

// The inductive stage runs Apalache, which needs Java: without MODELS_JAVA=1 it starts no server
// and no check, and its rows, and the searches its fault reads them for, are NOTRUN.
func TestInductiveNeedsJava(t *testing.T) {
	s, m, servers := inductiveFixture(t)
	s.java = false
	inner := answers{base: indOK, patched: indStep, simCatches: true}.capture(t)
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if isVerify(c) {
			t.Errorf("ran an inductive check without Java: %v", c.Args)
		}
		return inner(ctx, c)
	}
	s.runSearchForTest(t, *m, []string{"inductive", "simulate"})
	if len(servers.all()) != 0 {
		t.Fatalf("started %d Apalache servers without Java", len(servers.all()))
	}
	for _, key := range [][2]string{{"", "inductive"}, {"planted", "inductive"}, {"planted", "simulate"}} {
		row := rowFor(t, s.results.Rows, "proved", key[0], key[1])
		if row.Verdict.Status != verdict.NotRun || !strings.Contains(row.Verdict.Detail, "MODELS_JAVA=1") {
			t.Errorf("%s %s row = %+v, want NOTRUN naming MODELS_JAVA=1", key[0], key[1], row)
		}
	}
	if s.results.ExitCode() != 3 {
		t.Fatalf("exit %d, want 3: %q", s.results.ExitCode(), rowsOf(s.results.Rows))
	}
}

func TestCIPartsRunOnlyTheirOwnChecks(t *testing.T) {
	for _, tc := range []struct {
		name, part string
		rows       []string
		exit       int
	}{
		{"scripted", "scripted", []string{"typecheck PASS", "test PASS"}, 0},
		{"proof", "inductive", []string{"proved inductive PASS"}, 0},
		{"hold", "hold", []string{"mutex simulate PASS"}, 0},
		{"unconfirmed hold", "hold", []string{"simulate NORESULT"}, 1},
		{"witness", "witness", []string{"mutex simulate PASS", "reached simulate PASS", "simulate PASS"}, 0},
		{"unconfirmed witness", "witness", []string{"simulate NORESULT"}, 1},
		{"caught fault", "faults", []string{"proved planted simulate PASS"}, 0},
		{"escaped fault", "faults", []string{"proved planted simulate NOTRUN"}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := inductiveFixture(t)
			ci := m.Depths["ci"]
			ci.Exhaustive, ci.Inductive.Faults = nil, false
			ci.Legs = []manifest.Leg{
				{Name: "scripted", Part: manifest.PartScripted, Stages: []string{"typecheck", "test"}},
				{Name: "inductive", Part: manifest.PartInductive, Stages: []string{"inductive"}, Members: []string{"proved"}},
				{Name: "hold", Part: manifest.PartHold, Stages: []string{"simulate"}, Shards: 1, Seed: "0x51a7", Samples: 100},
				{Name: "witness", Part: manifest.PartWitness, Stages: []string{"simulate"}, Shards: 1, Seed: "0x51a7", Samples: 100, Members: []string{"reached"}},
				{Name: "faults", Part: manifest.PartFaults, Stages: []string{"simulate"}, Members: []string{"planted"}},
			}
			m.Depths["ci"] = ci
			capture := (answers{base: indOK, simCatches: tc.name == "caught fault"}).capture(t)
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if c.Args[1] == "typecheck" {
					if err := os.WriteFile(c.Args[len(c.Args)-1], []byte(`{"stage":"typechecking","modules":[{}],"types":{}}`), 0o600); err != nil {
						t.Fatal(err)
					}
					return checker.Output{}
				}
				if strings.HasPrefix(tc.name, "unconfirmed ") {
					return checker.Output{Text: "checker did not report a model verdict"}
				}
				return capture(ctx, c)
			}
			chosen, err := selection.Select(t.Context(), s.Root, []manifest.Model{*m}, selection.Options{
				Models: []string{m.ID}, Depth: "ci", Leg: tc.part, Jobs: 1,
			}, nil, io.Discard)
			if err != nil || len(chosen) != 1 {
				t.Fatalf("part %s did not select one model: %v (%v)", tc.part, chosen, err)
			}
			s.model(t.Context(), chosen[0], nil)
			if rows, exit := rowsOf(s.results.Rows), s.results.ExitCode(); !slices.Equal(rows, tc.rows) || exit != tc.exit {
				t.Fatalf("rows %q, exit %d; want %q, exit %d; report: %+v", rows, exit, tc.rows, tc.exit, s.results.Rows)
			}
		})
	}
}

func TestCIPartsProofObligations(t *testing.T) {
	const refuted = "[violation] Found an issue (10ms).\nerror: found a counterexample\n"
	for _, tc := range []struct {
		name                   string
		obligation             manifest.Obligation
		init, step, steps, inv string
		output                 checker.Output
		exit                   int
	}{
		{"init", manifest.ObligationInit, "init", "init", "0", "strong", checker.Output{Text: simOK}, 0},
		{"bad initiation", manifest.ObligationInit, "init", "init", "0", "strong", checker.Output{Code: 1, Text: refuted}, 1},
		{"control", manifest.ObligationFalseInit, "init", "init", "0", "false", checker.Output{Code: 1, Text: refuted}, 0},
		{"escaped control", manifest.ObligationFalseInit, "init", "init", "0", "false", checker.Output{Text: simOK}, 1},
		{"checker error is not a refutation", manifest.ObligationFalseInit, "init", "init", "0", "false", checker.Output{Code: 1, Text: "parse error"}, 1},
		{"preservation", manifest.ObligationPreserve, "proofAssume", "proofGroup", "1", "strong", checker.Output{Text: simOK}, 0},
		{"bad preservation", manifest.ObligationPreserve, "proofAssume", "proofGroup", "1", "strong", checker.Output{Code: 1, Text: refuted}, 1},
		{"implication", manifest.ObligationImplies, "proofAssume", "init", "0", "proved", checker.Output{Text: simOK}, 0},
		{"bad implication", manifest.ObligationImplies, "proofAssume", "init", "0", "proved", checker.Output{Code: 1, Text: refuted}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := inductiveFixture(t)
			leg := manifest.Leg{Name: "obligation", Part: manifest.PartInductive, Obligation: tc.obligation, Stages: []string{"inductive"}}
			if tc.obligation == manifest.ObligationPreserve {
				leg.Step = tc.step
			}
			if tc.obligation == manifest.ObligationImplies {
				leg.Members = []string{"proved"}
			}
			depth := m.Depths["ci"]
			depth.Legs = []manifest.Leg{leg}
			m.Depths["ci"] = depth
			chosen, err := selection.Select(t.Context(), s.Root, []manifest.Model{*m}, selection.Options{
				Models: []string{m.ID}, Depth: "ci", Leg: leg.Name, Jobs: 1,
			}, nil, io.Discard)
			if err != nil || len(chosen) != 1 || !chosen[0].NeedsJava("ci") {
				t.Fatalf("part must select one model with Java: %v (%v)", chosen, err)
			}
			calls := 0
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				calls++
				want := []string{"--init", tc.init, "--step", tc.step, "--max-steps", tc.steps, "--invariants", tc.inv}
				i := slices.Index(c.Args, "--init")
				if !isVerify(c) || slices.Contains(c.Args, "--inductive-invariant") || i < 0 || len(c.Args) < i+len(want) || !slices.Equal(c.Args[i:i+len(want)], want) {
					t.Fatalf("checker args %v, want one obligation %v", c.Args, want)
				}
				out := tc.output
				out.Elapsed = new(time.Second)
				return out
			}
			s.options.Report = filepath.Join(t.TempDir(), "report.jsonl")
			s.model(t.Context(), chosen[0], nil)
			if exit := s.results.ExitCode(); calls != 1 || exit != tc.exit {
				t.Fatalf("checker ran %d times and exited %d; want 1 run and exit %d: %+v", calls, exit, tc.exit, s.results.Rows)
			}
			if _, err := os.Stat(filepath.Join(filepath.Dir(s.options.Report), "inductive-fixture-obligation.out")); err != nil {
				t.Fatal(err)
			}
		})
	}
}
