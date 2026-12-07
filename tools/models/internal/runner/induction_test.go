package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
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

// inductionFixture is a model whose hold held names an induction: atInit from init, up and down
// from anyInit in one step each, and implied from anyInit, each a property Apalache checks.
// sibling and sibling2 are holds of held's selector group, and planted is a fault of held, at the
// depth's fault bound of 5m.
func inductionFixture(t *testing.T) (*session, *manifest.Model) {
	t.Helper()
	s, m := searchFixture(t)
	withFakeServers(t, s)
	proof := func(name, init, step, steps string) manifest.Property {
		p := apalacheProperty(name, "hold")
		p.Quint.Init, p.Quint.Step, p.Quint.Steps = init, step, json.Number(steps)
		return p
	}
	m.Properties = []manifest.Property{
		{Name: "held", Kind: "hold", Induction: &manifest.Induction{Init: "atInit", Steps: []string{"up", "down"}, Implies: "implied"}},
		{Name: "sibling", Kind: "hold"}, {Name: "sibling2", Kind: "hold"},
		proof("atInit", "", "", "0"), proof("up", "anyInit", "stepUp", "1"), proof("down", "anyInit", "stepDown", "1"), proof("implied", "anyInit", "", "0"),
	}
	f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
	f.Violates = "held"
	m.Faults = []manifest.Fault{f}
	m.Depths["ci"].Exhaustive.Timeouts["fault"] = "5m"
	return s, m
}

// inductionChecks answers each check by what it checks: an answer the test names for a proof or
// a TLC operator, else a clean Apalache check of the proof, a counterexample to held in the
// fault's tree, and a clean TLC run. runs lists each Apalache check as "verify <proof>", each TLC
// run as "<selectors> <tree>: <operator> <timeout>" and each simulation by its flags.
func inductionChecks(t *testing.T, answers map[string]checker.Run, runs *[]string) checker.Run {
	var mu sync.Mutex
	add := func(run string) {
		mu.Lock()
		defer mu.Unlock()
		*runs = append(*runs, run)
	}
	return func(ctx context.Context, c checker.Command) checker.Output {
		switch {
		case c.Args[0] == "git":
			return checker.Capture(ctx, c)
		case isTranspile(c):
			out := transpiledFrom(t, c)
			out.Text = strings.Replace(out.Text, "source: ", "source: "+selectorsOf(c)+" ", 1)
			return out
		case isVerify(c):
			name := strings.TrimPrefix(c.Args[len(c.Args)-1], "--invariant=")
			add("verify " + name)
			if answer := answers[name]; answer != nil {
				return answer(ctx, c)
			}
			return apalacheRun{status: "ok", invariants: []string{name}}.answer(t, c)
		case isTLC(c):
			source, op := tlcSourceOf(t, c), tlcCheckOf(t, c)
			add(source + ": " + op + " " + c.Timeout.String())
			if answer := answers[op]; answer != nil {
				return answer(ctx, c)
			}
			if strings.HasSuffix(source, " fault") && op == "q_inv == held" {
				return checker.Output{Text: tlcBad, Code: 12}
			}
			return checker.Output{Text: tlcOK}
		}
		add("simulate " + strings.Join(c.Args[slices.Index(c.Args, "--main")+2:], " "))
		return checker.Output{Text: simOK}
	}
}

// tlcOfHeld lists the TLC runs, on any tree, whose operator reads held.
func tlcOfHeld(runs []string) []string {
	return slices.DeleteFunc(slices.Clone(runs), func(run string) bool {
		_, op, ok := strings.Cut(run, ": ")
		return !ok || !strings.Contains(op, "held")
	})
}

const heldByInduction = "held  PASS holds by induction: its init proof atInit, step proofs up, down and implication implied passed in this run"

// proofRows are the rows of held's siblings and proofs where each passes.
var proofRows = []string{"sibling  PASS no violation of sibling found", "sibling2  PASS no violation of sibling2 found",
	"atInit  PASS no violation of atInit found within 0 steps", "up  PASS no violation of up found within 1 steps",
	"down  PASS no violation of down found within 1 steps", "implied  PASS no violation of implied found within 0 steps"}

// A step proof that fails or times out leaves held without a result, naming the proof, never a
// failure of held, as the proof's own row fails or has no result; held's fault then has no result
// either, and no TLC run of held happens on the unpatched tree or the fault's.
func TestAStepProofThatDoesNotPassLeavesTheHoldAndItsFaultWithoutAResult(t *testing.T) {
	violated := func(_ context.Context, c checker.Command) checker.Output {
		return apalacheRun{status: "violation", message: "found a counterexample", invariants: []string{"up"}, states: 2, code: 1}.answer(t, c)
	}
	for _, tc := range []struct {
		name   string
		answer checker.Run
		up     string
	}{
		{"fails", violated, "FAIL up was violated within 1 steps"},
		{"times out", func(_ context.Context, c checker.Command) checker.Output { return timedOut(c) }, "NORESULT timed out after 30s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := inductionFixture(t)
			var runs []string
			s.Capture = inductionChecks(t, map[string]checker.Run{"up": tc.answer}, &runs)
			s.runSearchForTest(t, *m, []string{"exhaustive"})
			want := slices.Concat([]string{"held  NORESULT induction proof up did not pass: " + tc.up}, proofRows,
				[]string{"held planted NORESULT unpatched property did not pass"})
			want[4] = "up  " + tc.up
			if got := rowsOf(s.results.Rows); !slices.Equal(got, want) || s.results.ExitCode() != 1 {
				t.Fatalf("exit %d; rows\n%s\nwant\n%s", s.results.ExitCode(), strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			if held := tlcOfHeld(runs); len(held) != 0 {
				t.Fatalf("TLC ran held: %q", held)
			}
		})
	}
}

// A proof the run does not check, as a --property that leaves it out, gives held no result
// naming it, at once where the run checks none of held's proofs: held has no TLC run in place of
// its proofs, on either tree.
func TestAProofTheRunDoesNotCheckLeavesTheHoldWithoutAResult(t *testing.T) {
	for _, tc := range []struct {
		name, missing string
		keep          func(manifest.Property) bool
	}{
		{"one proof", "down", func(p manifest.Property) bool { return p.Name != "down" }},
		{"every proof", "atInit", func(p manifest.Property) bool { return !p.Quint.Bounded() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := inductionFixture(t)
			var runs []string
			s.Capture = inductionChecks(t, nil, &runs)
			model := selected(*m, "exhaustive")
			model.Properties = slices.DeleteFunc(slices.Clone(model.Properties), func(p manifest.Property) bool { return !tc.keep(p) })
			s.model(t.Context(), model, nil)
			got := rowsOf(s.results.Rows)
			want := "held  NORESULT the run checks " + tc.missing + " at no stage, so held has no induction proof to stand on"
			if len(got) == 0 || got[0] != want || got[len(got)-1] != "held planted NORESULT unpatched property did not pass" || s.results.ExitCode() != 1 {
				t.Fatalf("rows\n%s\nwant first %q", strings.Join(got, "\n"), want)
			}
			if held := tlcOfHeld(runs); len(held) != 0 {
				t.Fatalf("TLC ran held: %q", held)
			}
		})
	}
}

// held's unpatched TLC search never runs: not in its group's combined run, and not alone after a
// combined violation that leaves its siblings to their reruns.
func TestAnInductionHoldHasNoUnpatchedTLCRun(t *testing.T) {
	combined := "q_inv == sibling /\\ sibling2"
	for _, tc := range []struct {
		name    string
		answers map[string]checker.Run
		want    []string
	}{
		{"passing", nil, []string{"init/step baseline: " + combined + " 30m0s"}},
		{"after a combined violation", map[string]checker.Run{combined: func(context.Context, checker.Command) checker.Output {
			return checker.Output{Text: tlcBad, Code: 12}
		}}, []string{"init/step baseline: " + combined + " 30m0s", "init/step baseline: q_inv == sibling 15m0s", "init/step baseline: q_inv == sibling2 15m0s"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := inductionFixture(t)
			var runs []string
			s.Capture = inductionChecks(t, tc.answers, &runs)
			s.runSearchForTest(t, *m, []string{"exhaustive"})
			var baseline []string
			for _, run := range runs {
				if strings.Contains(run, " baseline: ") {
					baseline = append(baseline, run)
				}
			}
			if !slices.Equal(baseline, tc.want) || rowsOf(s.results.Rows)[0] != heldByInduction {
				t.Fatalf("unpatched TLC runs %q, want %q; rows\n%s", baseline, tc.want, strings.Join(rowsOf(s.results.Rows), "\n"))
			}
		})
	}
}

// Where every proof passes, held passes, in a row of the pipeline that names its proofs, and its
// fault runs held's own TLC check, from held's initializer and step, on the fault's tree at the
// fault's bound, which catches it.
func TestAnInductionHoldPassesAndItsFaultRunsItsOwnTLCCheck(t *testing.T) {
	s, m := inductionFixture(t)
	var runs []string
	s.Capture = inductionChecks(t, nil, &runs)
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	want := slices.Concat([]string{heldByInduction}, proofRows, []string{"held planted PASS caught: held was violated"})
	if got := rowsOf(s.results.Rows); !slices.Equal(got, want) || s.results.ExitCode() != 0 {
		t.Fatalf("exit %d; rows\n%s\nwant\n%s", s.results.ExitCode(), strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if held := tlcOfHeld(runs); !slices.Equal(held, []string{"init/step fault: q_inv == held 5m0s"}) {
		t.Fatalf("TLC runs of held %q, want its fault's alone", held)
	}
	row := s.results.Rows[0]
	if row.Stage != "exhaustive" || row.Backend != report.Pipeline || row.Bounds != "induction init=atInit steps=up,down implies=implied" || row.Elapsed != nil {
		t.Fatalf("held's row %s", row.Line())
	}
}

// inductionJob runs the fixture as one Job of its row, with up's bound at 5m and the store at
// dir, and returns the session and the checks it ran.
func inductionJob(t *testing.T, dir string, deadline time.Time) (*session, []string) {
	t.Helper()
	s, m := inductionFixture(t)
	m.Properties[4].Timeout = "5m"
	ck, err := OpenCheckpoints(dir, "fixture", "ci", "row", continuedCommit, 1, deadline)
	if err != nil {
		t.Fatal(err)
	}
	s.options.Checkpoints = ck
	var runs []string
	s.Capture = inductionChecks(t, nil, &runs)
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	return s, runs
}

// A proof the Job leaves to the row's next Job leaves held to it too, and held's fault: both give
// no result naming the continuation, so the row continues. The next Job runs the proof, reads
// what ended, computes held's row again from the proofs' rows and runs the fault.
func TestAProofLeftToTheNextJobLeavesTheHoldAndItsFaultToIt(t *testing.T) {
	store := t.TempDir()
	s, runs := inductionJob(t, store, time.Now().Add(wrapUp+2*time.Minute))
	tail := "; row row continues in its next Job, from its TLC checkpoints in " + store + " (job fixture --depth ci --row row --commit " + continuedCommit + ")"
	rows := s.results.Rows
	held, fault := rows[0].Verdict, rows[len(rows)-1].Verdict
	if held.Status != verdict.NoResult || !strings.HasPrefix(held.Detail, "induction proof up did not pass: NORESULT left for the next Job: its 300s bound passes ") ||
		!strings.HasSuffix(held.Detail, tail) || fault.Status != verdict.NoResult || fault.Detail != held.Detail {
		t.Fatalf("rows\n%s", strings.Join(rowsOf(rows), "\n"))
	}
	if status := s.outcomeStatus(s.results.ExitCode(), nil); status != outcomeContinues {
		t.Fatalf("outcome %s, want %s", status, outcomeContinues)
	}
	if slices.Contains(runs, "verify up") || len(tlcOfHeld(runs)) != 0 {
		t.Fatalf("first Job ran %q", runs)
	}
	s, runs = inductionJob(t, store, time.Time{})
	if want := []string{"verify up", "init/step fault: q_inv == held 5m0s"}; !slices.Equal(runs, want) {
		t.Fatalf("second Job ran %q, want %q", runs, want)
	}
	want := slices.Concat([]string{heldByInduction}, proofRows, []string{"held planted PASS caught: held was violated"})
	if got := rowsOf(s.results.Rows); !slices.Equal(got, want) || s.outcomeStatus(s.results.ExitCode(), nil) != outcomePass {
		t.Fatalf("rows\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The simulate stage samples an unstaged hold with induction in its group's one simulation, as it
// samples any hold; only exhaustive takes its row from its proofs.
func TestSimulationSamplesAnInductionHoldInItsGroupsRun(t *testing.T) {
	s, m := inductionFixture(t)
	m.Faults = nil
	var runs []string
	s.Capture = inductionChecks(t, nil, &runs)
	s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
	if !slices.Contains(runs, "simulate --invariants held sibling sibling2") || len(tlcOfHeld(runs)) != 0 {
		t.Fatalf("runs %q", runs)
	}
	i := slices.IndexFunc(s.results.Rows, func(row report.Row) bool { return row.Property == "held" && row.Stage == "exhaustive" })
	if i < 0 || s.results.Rows[i].Verdict.Status != verdict.Pass || s.results.Rows[i].Backend != report.Pipeline {
		t.Fatalf("rows\n%s", strings.Join(rowsOf(s.results.Rows), "\n"))
	}
}

// Without Java held's row is NOTRUN as any exhaustive row is, and names its proofs.
func TestWithoutJavaAnInductionHoldIsNotRun(t *testing.T) {
	s, m := inductionFixture(t)
	s.java = false
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] != "git" {
			t.Fatalf("started a checker without Java: %v", c.Args)
		}
		return checker.Capture(ctx, c)
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	row := s.results.Rows[0]
	if row.Property != "held" || row.Verdict.Status != verdict.NotRun || row.Bounds != "induction init=atInit steps=up,down implies=implied" || s.results.ExitCode() != 3 {
		t.Fatalf("rows\n%s", strings.Join(rowsOf(s.results.Rows), "\n"))
	}
}

// An interrupt while a proof runs ends the run: the proofs after it never start, so their rows
// never come, and held's wait for them ends with the run rather than holding the stage open; held
// has no TLC run in their place.
func TestAnInterruptDuringAProofEndsTheRun(t *testing.T) {
	s, m := inductionFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var runs []string
	s.Capture = inductionChecks(t, map[string]checker.Run{"atInit": func(context.Context, checker.Command) checker.Output {
		cancel()
		return checker.Output{Code: -1, Problem: "interrupted"}
	}}, &runs)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		s.model(ctx, selected(*m, "exhaustive"), nil)
	}()
	select {
	case <-ended:
	case <-time.After(30 * time.Second):
		t.Fatal("the run did not end after the interrupt")
	}
	if slices.Contains(runs, "verify up") || len(tlcOfHeld(runs)) != 0 {
		t.Fatalf("runs %q", runs)
	}
}

// inductionModel is a model whose holds held and held2 share the init proof atInit and the step
// proof up, each with an implication of its own, beside second, a hold of their selector group.
const inductionModel = `module main {
  var x: int
  action init = x' = 0
  action step = x' = x
  action anyInit = x' = 1
  action stepUp = x' = x + 1
  val held = true
  val held2 = true
  val second = true
  val atInit = true
  val up = true
  val implied = true
  val implied2 = true
}
`

// The row of two holds with induction is its Job's: it runs the proofs they name, each once,
// though both name the init and step proofs, and no TLC search of either hold, then their faults
// and the proofs' faults; and the bounds of the commands it runs add up to the row's bound.
func TestARowOfInductionHoldsRunsEachProofOnceWithinItsBound(t *testing.T) {
	s, _ := searchFixture(t)
	withFakeServers(t, s)
	s.options.Depth = "deep"
	const dir = "tests/models/induction"
	file(t, s.Root, dir+"/README.md", "")
	file(t, s.Root, dir+"/model.qnt", inductionModel)
	lines := strings.Split(inductionModel, "\n")
	patch := func(name, line string) string {
		path := dir + "/faults/" + name + ".patch"
		at := slices.Index(lines, "  val "+line+" = true")
		file(t, s.Root, path, fmt.Sprintf("--- a/%[1]s/model.qnt\n+++ b/%[1]s/model.qnt\n@@ -%[2]d,3 +%[2]d,3 @@\n %[3]s\n-%[4]s\n+  val %[5]s = false\n %[6]s\n",
			dir, at, lines[at-1], lines[at], line, lines[at+1]))
		return path
	}
	apalache := func(name, init, step string, steps int, timeout string) map[string]any {
		call := map[string]any{"backend": "apalache", "steps": steps}
		if init != "" {
			call["init"] = init
		}
		if step != "" {
			call["step"] = step
		}
		return map[string]any{"name": name, "kind": "hold", "stage": "exhaustive", "timeout": timeout, "quint": call}
	}
	exhaustive := map[string]any{"workers": 1, "heap": "1G", "timeouts": map[string]any{"hold": "1m", "fault": "5m", "transpile": "10s"}}
	model := map[string]any{
		"id": "induction", "kind": "quint", "protocol": "A counter whose holds are proved by induction.", "owner": "DEMO-1", "dir": dir, "code": []any{},
		"quint": map[string]any{"main": "model.qnt", "module": "main", "tests": []any{}},
		"properties": []any{
			map[string]any{"name": "held", "kind": "hold", "induction": map[string]any{"init": "atInit", "steps": []any{"up"}, "implies": "implied"}},
			map[string]any{"name": "held2", "kind": "hold", "induction": map[string]any{"init": "atInit", "steps": []any{"up"}, "implies": "implied2"}},
			map[string]any{"name": "second", "kind": "hold"},
			apalache("atInit", "", "", 0, "2m"), apalache("up", "anyInit", "stepUp", 1, "3m"),
			apalache("implied", "anyInit", "", 0, "4m"), apalache("implied2", "anyInit", "", 0, "1m"),
		},
		"faults": []any{
			map[string]any{"name": "no-held", "patch": patch("no-held", "held"), "violates": "held"},
			map[string]any{"name": "loose-up", "patch": patch("loose-up", "up"), "violates": "up"},
		},
		"inputs": []any{},
		"depths": map[string]any{
			"ci":   map[string]any{"limit": "5m", "exhaustive": exhaustive},
			"deep": map[string]any{"exhaustive": exhaustive},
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
	m := catalog.Models()[0]
	rows := m.Rows("deep")
	if len(rows) != 1 || rows[0].Name != "holds:model.qnt:main" {
		t.Fatalf("rows %+v, want the holds' row alone", rows)
	}
	var total time.Duration
	var commands []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		total += c.Timeout
		source, _ := os.ReadFile(filepath.Join(c.Dir, "model.qnt"))
		patched := strings.Contains(string(source), " = false")
		switch {
		case isVerify(c):
			name := strings.TrimPrefix(c.Args[len(c.Args)-1], "--invariant=")
			commands = append(commands, fmt.Sprintf("verify %s patched=%t %v", name, patched, c.Timeout))
			if patched {
				return apalacheRun{status: "violation", message: "found a counterexample", invariants: []string{name}, states: 2, code: 1}.answer(t, c)
			}
			return apalacheRun{status: "ok", invariants: []string{name}}.answer(t, c)
		case isTranspile(c):
			commands = append(commands, fmt.Sprintf("compile patched=%t %v", patched, c.Timeout))
			out := selectorTranspile(c)
			if patched {
				out.Text = strings.Replace(out.Text, "source: ", "source: patched ", 1)
			}
			return out
		}
		op := tlcCheckOf(t, c)
		patched = strings.HasPrefix(tlcSourceOf(t, c), "patched")
		commands = append(commands, fmt.Sprintf("tlc %s patched=%t %v", op, patched, c.Timeout))
		if patched {
			return checker.Output{Text: tlcBad, Code: 12}
		}
		return checker.Output{Text: tlcOK}
	}
	run, r, _ := m.RowRun("deep", rows[0].Name)
	s.model(t.Context(), selection.Model{Model: run, Stages: r.Stages()}, nil)
	var got []string
	for _, result := range s.results.Rows {
		got = append(got, strings.TrimSpace(result.Property+" "+result.Fault)+" "+result.Verdict.Status)
	}
	want := []string{"held PASS", "held2 PASS", "second PASS", "atInit PASS", "up PASS", "implied PASS", "implied2 PASS", "held no-held PASS", "up loose-up PASS"}
	if !slices.Equal(got, want) {
		t.Fatalf("rows %q, want %q", got, want)
	}
	wantCommands := []string{"compile patched=false 10s", "tlc q_inv == second patched=false 1m0s",
		"verify atInit patched=false 2m0s", "verify up patched=false 3m0s", "verify implied patched=false 4m0s", "verify implied2 patched=false 1m0s",
		"compile patched=true 10s", "tlc q_inv == held patched=true 5m0s", "verify up patched=true 3m0s"}
	if !slices.Equal(commands, wantCommands) {
		t.Fatalf("commands\n%s\nwant\n%s", strings.Join(commands, "\n"), strings.Join(wantCommands, "\n"))
	}
	if rows[0].Bound.Cmp(big.NewInt(int64(total))) != 0 {
		t.Fatalf("row bound %v, runner bounds %v", time.Duration(rows[0].Bound.Int64()), total)
	}
}
