package runner

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// A leg's run reports only the checks its own stages decide, so the Go leg of a model passes
// without the temporal property and the Quint fault that its other leg decides. `--stage go-tests`
// alone reports both as NOTRUN, and the run exits 3.
func TestALegReportsOnlyTheChecksItsStagesDecide(t *testing.T) {
	for _, tc := range []struct {
		name string
		o    selection.Options
		want []string
		exit int
	}{
		{"--leg go", selection.Options{Leg: "go"}, []string{"agrees go-tests PASS"}, 0},
		{"--stage go-tests", selection.Options{Stages: []string{"go-tests"}}, []string{
			"live exhaustive NOTRUN", "agrees go-tests PASS", "mutex no-guard exhaustive NOTRUN"}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "live", Kind: "hold", Temporal: true}, {Name: "agrees", Kind: "hold", GoTest: "comparison"}}
			m.Faults = []manifest.Fault{{Name: "no-guard", Violates: "mutex", Patch: "patches/no-guard.patch"}}
			ci := m.Depths["ci"]
			ci.Legs = []manifest.Leg{{Name: "quint", Stages: []string{"typecheck", "simulate", "exhaustive"}}, {Name: "go", Stages: []string{"go-tests"}}}
			m.Depths["ci"] = ci
			s.Capture = func(_ context.Context, c checker.Command) checker.Output {
				switch {
				case c.Args[0] == "go" && c.Args[1] == "list":
					return checker.Output{Text: goPackage + "\n"}
				case c.Args[0] == "go" && slices.Contains(c.Args, "-list"):
					return checker.Output{Text: "TestComp\n"}
				case c.Args[0] == "go":
					return checker.Output{Text: goEvents("TestComp", "pass")}
				}
				t.Errorf("the Go leg ran a checker of another leg: %v", c.Args)
				return checker.Output{}
			}
			o := tc.o
			o.Models, o.Depth, o.Jobs = []string{m.ID}, "ci", 1
			models, err := selection.Select(t.Context(), s.Root, []manifest.Model{*m}, o, nil, io.Discard)
			if err != nil || len(models) != 1 {
				t.Fatalf("select: %v (%v)", models, err)
			}
			s.model(t.Context(), models[0], nil)
			var rows []string
			for _, row := range s.results.Rows {
				rows = append(rows, strings.Join(strings.Fields(row.Property+" "+row.Fault+" "+row.Stage+" "+row.Verdict.Status), " "))
			}
			if !slices.Equal(rows, tc.want) || s.results.ExitCode() != tc.exit {
				t.Fatalf("rows %q exit %d, want %q exit %d", rows, s.results.ExitCode(), tc.want, tc.exit)
			}
		})
	}
}

// twoJobModel is a Quint model whose ci depth runs as two jobs, as ci-fold's does: holds routes the
// hold mutex to simulate there, the model leg runs every check of the depth, and the faults leg runs
// every planted fault, no-guard of mutex and stall of the temporal live by TLC, and drift of agrees
// after agrees' Go test. Its deep depth has neither.
func twoJobModel(t *testing.T) (*session, *manifest.Model) {
	t.Helper()
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "reached", Kind: "witness"}, {Name: "live", Kind: "hold", Temporal: true},
		{Name: "agrees", Kind: "hold", GoTest: "comparison"}}
	noGuard := faultPatch(t, s, "no-guard", "model/model.qnt", "baseline", "no-guard")
	noGuard.Violates, noGuard.Stage = "mutex", "exhaustive"
	stall := faultPatch(t, s, "stall", "model/model.qnt", "baseline", "stall")
	stall.Violates, stall.Stage = "live", "exhaustive"
	drift := faultPatch(t, s, "drift", "source/logic.go", "baseline", "drift")
	drift.Violates = "agrees"
	m.Faults = []manifest.Fault{noGuard, stall, drift}
	ci := m.Depths["ci"]
	m.Depths["deep"] = manifest.Depth{Exhaustive: ci.Exhaustive}
	ci.Holds = "simulate"
	ci.Legs = []manifest.Leg{{Name: "model", Stages: []string{"simulate", "exhaustive", "go-tests"}}, {Name: "faults", Stages: []string{"go-tests"}, Faults: true}}
	m.Depths["ci"] = ci
	return s, m
}

// searches collects the checks twoJobChecker notes, as "<checker> <tree> <what it checks>". The
// stages run side by side, so two stages can note at once, and in no fixed order.
type searches struct {
	mu   sync.Mutex
	list []string
}

func (s *searches) note(search string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = append(s.list, search)
}

func (s *searches) sorted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Sorted(slices.Values(s.list))
}

// twoJobChecker answers the checkers of twoJobModel and notes each check in searched. A sampled
// witness misses, so TLC decides it; TLC finds the counterexample of no-guard and of stall in their
// patched trees, and drift fails agrees' Go test.
func twoJobChecker(t *testing.T, searched *searches) checker.Run {
	return func(ctx context.Context, c checker.Command) checker.Output {
		switch {
		case c.Args[0] == "git":
			return checker.Capture(ctx, c)
		case isTranspile(c):
			return transpiledFrom(t, c)
		case isTLC(c):
			source, check := tlcSourceOf(t, c), tlcCheckOf(t, c)
			searched.note("tlc " + source + " " + check)
			switch {
			case source == "no-guard":
				return checker.Output{Text: tlcBad, Code: 12}
			case source == "stall":
				return checker.Output{Text: tlcTemporalViolated, Code: 13}
			case strings.HasPrefix(check, "q_noObservation0 =="):
				return checker.Output{Text: tlcWitness, Code: 12}
			}
			return checker.Output{Text: tlcOK}
		case c.Args[0] == "go" && c.Args[1] == "list":
			return checker.Output{Text: goPackage + "\n"}
		case c.Args[0] == "go" && slices.Contains(c.Args, "-list"):
			return checker.Output{Text: "TestComp\n"}
		case c.Args[0] == "go":
			code, err := os.ReadFile(filepath.Join(c.Dir, "../source/logic.go"))
			if err != nil {
				t.Error(err)
				return checker.Output{Code: 1}
			}
			searched.note("go " + strings.TrimSpace(string(code)))
			if string(code) == "drift\n" {
				return checker.Output{Text: goEvents("TestComp", "fail"), Code: 1}
			}
			return checker.Output{Text: goEvents("TestComp", "pass")}
		case c.Args[1] == "run":
			searched.note("simulate " + sourceOf(t, c) + " " + strings.Join(c.Args[slices.Index(c.Args, "--main")+2:], " "))
			if slices.Contains(c.Args, "--witnesses") {
				return checker.Output{Text: "[warning] No violation found, but no trace reached reached (2ms).\n"}
			}
			return checker.Output{Text: simOK}
		}
		t.Errorf("an unexpected checker: %v", c.Args)
		return checker.Output{Code: 1}
	}
}

// runSelected selects m as `run` does with o, runs it and gives its rows as "<property> <fault>
// <stage> <status>".
func runSelected(t *testing.T, s *session, m manifest.Model, o selection.Options) []string {
	t.Helper()
	o.Models, o.Jobs = []string{m.ID}, s.options.Jobs
	models, err := selection.Select(t.Context(), s.Root, []manifest.Model{m}, o, nil, io.Discard)
	if err != nil || len(models) != 1 {
		t.Fatalf("select: %v (%v)", models, err)
	}
	s.options.Depth, s.results.Models = o.Depth, models
	s.model(t.Context(), models[0], nil)
	var rows []string
	for _, row := range s.results.Rows {
		rows = append(rows, strings.Join(strings.Fields(row.Property+" "+row.Fault+" "+row.Stage+" "+row.Verdict.Status), " "))
	}
	return rows
}

// The faults leg reports agrees' Go test and a row for each planted fault, and nothing else: it
// searches no-guard and stall with TLC in their patched trees, checks no unpatched Quint tree and
// reports no NOTRUN for live, which it does not check, and runs drift after agrees' plain Go test.
// Its summary and report end mutex and live, which it selects only for their faults, by those
// faults' rows.
func TestTheFaultsLegRunsEachFaultWithoutABaseline(t *testing.T) {
	s, m := twoJobModel(t)
	searched := &searches{}
	s.Capture = twoJobChecker(t, searched)
	rows := runSelected(t, s, *m, selection.Options{Depth: "ci", Leg: "faults"})
	want := []string{"agrees go-tests " + verdict.Pass, "mutex no-guard exhaustive " + verdict.Pass, "live stall exhaustive " + verdict.Pass, "agrees drift go-tests " + verdict.Pass}
	if !slices.Equal(rows, want) || s.results.ExitCode() != 0 {
		t.Fatalf("rows %q exit %d, want %q exit 0", rows, s.results.ExitCode(), want)
	}
	if want := []string{"go baseline", "go drift", "tlc no-guard q_inv == mutex", "tlc stall q_temporalProps == live"}; !slices.Equal(searched.sorted(), want) ||
		slices.Index(searched.list, "go drift") < slices.Index(searched.list, "go baseline") {
		t.Fatalf("checks %q, want %q with drift's after agrees' Go test", searched.list, want)
	}
	if summary := s.results.Summary(); strings.Contains(summary, "not decided by this run") || !strings.Contains(summary, "All selected checks passed.") {
		t.Fatalf("summary:\n%s", summary)
	}
	path := filepath.Join(t.TempDir(), "events.jsonl")
	if err := s.results.Write(path); err != nil {
		t.Fatal(err)
	}
	ended := map[string]string{}
	for _, e := range reportEvents(t, path) {
		if e.Package == "models:"+m.ID && e.Test != "" && e.Action != "output" {
			ended[e.Test] = e.Action
		}
	}
	if want := map[string]string{"mutex": "pass", "live": "pass", "agrees": "pass"}; !maps.Equal(ended, want) {
		t.Fatalf("each test's last event %v, want %v", ended, want)
	}
}

// The model leg runs no planted fault, and at ci decides mutex by simulation alone, so no TLC run
// checks it; TLC still decides the witness, which the samples missed, and the temporal live.
func TestTheModelLegRunsNoFault(t *testing.T) {
	s, m := twoJobModel(t)
	searched := &searches{}
	s.Capture = twoJobChecker(t, searched)
	rows := runSelected(t, s, *m, selection.Options{Depth: "ci", Leg: "model"})
	want := []string{"mutex simulate " + verdict.Pass, "reached simulate " + verdict.Deferred, "reached exhaustive " + verdict.Pass, "live exhaustive " + verdict.Pass, "agrees go-tests " + verdict.Pass}
	if !slices.Equal(rows, want) || s.results.ExitCode() != 0 {
		t.Fatalf("rows %q exit %d, want %q exit 0", rows, s.results.ExitCode(), want)
	}
	if want := []string{"go baseline", "simulate baseline --invariants mutex", "simulate baseline --no-invariant --witnesses reached", "tlc baseline q_noObservation0 == ~reached", "tlc baseline q_temporalProps == live"}; !slices.Equal(searched.sorted(), want) {
		t.Fatalf("checks %q, want %q", searched.sorted(), want)
	}
}

// threeJobModel is twoJobModel with its faults leg split by kind, as ci-fold's ci depth runs in
// three jobs: a leg of the Quint faults, no-guard and stall, which typechecks the model and sets
// workers, its TLC workers, and a leg of the Go fault drift. The depth's exhaustive workers are 2.
func threeJobModel(t *testing.T, workers json.Number) (*session, *manifest.Model) {
	t.Helper()
	s, m := twoJobModel(t)
	ci := m.Depths["ci"]
	ci.Exhaustive.Workers = "2"
	ci.Legs = []manifest.Leg{ci.Legs[0],
		{Name: "quint-faults", Stages: []string{"typecheck"}, Faults: true, FaultKind: "quint", Workers: workers},
		{Name: "go-faults", Stages: []string{"go-tests"}, Faults: true, FaultKind: "go"}}
	m.Depths["ci"] = ci
	return s, m
}

// The leg of Quint faults searches no-guard and stall with TLC with the workers it sets, in place
// of the depth's exhaustive workers, which it keeps where it sets none, and each fault row's bounds
// name them. It runs no Go test and no Go fault.
func TestTheFaultsLegsSearchesTakeItsWorkers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		workers json.Number
		want    string
	}{
		{"the leg's", "4", "4"},
		{"the depth's", "", "2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := threeJobModel(t, tc.workers)
			searched := &searches{}
			answer := twoJobChecker(t, searched)
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				switch {
				case len(c.Args) > 1 && c.Args[1] == "typecheck":
					if err := os.WriteFile(c.Args[len(c.Args)-1], []byte(`{"stage":"typechecking","modules":[{}],"types":{}}`), 0o600); err != nil {
						t.Error(err)
					}
					return checker.Output{}
				case isTLC(c):
					searched.note("workers " + c.Args[slices.Index(c.Args, "-workers")+1])
				}
				return answer(ctx, c)
			}
			rows := runSelected(t, s, *m, selection.Options{Depth: "ci", Leg: "quint-faults"})
			want := []string{"typecheck " + verdict.Pass, "mutex no-guard exhaustive " + verdict.Pass, "live stall exhaustive " + verdict.Pass}
			if !slices.Equal(rows, want) || s.results.ExitCode() != 0 {
				t.Fatalf("rows %q exit %d, want %q exit 0", rows, s.results.ExitCode(), want)
			}
			if want := []string{"tlc no-guard q_inv == mutex", "tlc stall q_temporalProps == live", "workers " + tc.want, "workers " + tc.want}; !slices.Equal(searched.sorted(), want) {
				t.Fatalf("checks %q, want %q", searched.sorted(), want)
			}
			for _, row := range s.results.Rows[1:] {
				if !strings.Contains(row.Bounds, "workers="+tc.want+" ") {
					t.Errorf("%s bounds %q, want workers=%s", row.Fault, row.Bounds, tc.want)
				}
			}
		})
	}
}

// The leg of Go faults runs agrees' plain Go test, then drift, and no TLC search.
func TestTheLegOfGoFaultsRunsOnlyTheGoFaults(t *testing.T) {
	s, m := threeJobModel(t, "")
	searched := &searches{}
	s.Capture = twoJobChecker(t, searched)
	rows := runSelected(t, s, *m, selection.Options{Depth: "ci", Leg: "go-faults"})
	want := []string{"agrees go-tests " + verdict.Pass, "agrees drift go-tests " + verdict.Pass}
	if !slices.Equal(rows, want) || s.results.ExitCode() != 0 {
		t.Fatalf("rows %q exit %d, want %q exit 0", rows, s.results.ExitCode(), want)
	}
	if want := []string{"go baseline", "go drift"}; !slices.Equal(searched.list, want) {
		t.Fatalf("checks %q, want %q", searched.list, want)
	}
}

// At ci holds routes mutex to simulate also in a run of the whole depth, which searches each fault
// with TLC with no baseline. At deep TLC still checks mutex, and no-guard still waits for that
// check: mutex's TLC run lasts long enough for a fault that did not wait to start beside it.
func TestHoldsSimulateRoutesTheHoldAtCIAlone(t *testing.T) {
	t.Run("ci", func(t *testing.T) {
		s, m := twoJobModel(t)
		searched := &searches{}
		s.Capture = twoJobChecker(t, searched)
		rows := runSelected(t, s, *m, selection.Options{Depth: "ci", Stages: []string{"simulate", "exhaustive"}})
		want := []string{"mutex simulate " + verdict.Pass, "reached simulate " + verdict.Deferred, "reached exhaustive " + verdict.Pass, "live exhaustive " + verdict.Pass,
			"mutex no-guard exhaustive " + verdict.Pass, "live stall exhaustive " + verdict.Pass}
		if !slices.Equal(rows, want) || s.results.ExitCode() != 0 {
			t.Fatalf("rows %q exit %d, want %q exit 0", rows, s.results.ExitCode(), want)
		}
		if slices.Contains(searched.sorted(), "tlc baseline q_inv == mutex") {
			t.Fatalf("TLC checked mutex at ci: %q", searched.sorted())
		}
	})
	t.Run("deep", func(t *testing.T) {
		s, m := twoJobModel(t)
		s.options.Jobs = 4
		searched := &searches{}
		answer := twoJobChecker(t, searched)
		var holdEnded atomic.Bool
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			if !isTLC(c) {
				return answer(ctx, c)
			}
			source := tlcSourceOf(t, c)
			if source == "no-guard" && !holdEnded.Load() {
				t.Error("no-guard started before TLC checked mutex")
			}
			out := answer(ctx, c)
			if source == "baseline" && tlcCheckOf(t, c) == "q_inv == mutex" {
				time.Sleep(200 * time.Millisecond)
				holdEnded.Store(true)
			}
			return out
		}
		rows := runSelected(t, s, *m, selection.Options{Depth: "deep", Stages: []string{"exhaustive"}})
		want := []string{"mutex exhaustive " + verdict.Pass, "reached exhaustive " + verdict.Pass, "live exhaustive " + verdict.Pass,
			"mutex no-guard exhaustive " + verdict.Pass, "live stall exhaustive " + verdict.Pass}
		if !slices.Equal(rows, want) || s.results.ExitCode() != 0 {
			t.Fatalf("rows %q exit %d, want %q exit 0", rows, s.results.ExitCode(), want)
		}
		if !slices.Contains(searched.sorted(), "tlc baseline q_inv == mutex") {
			t.Fatalf("TLC did not check mutex at deep: %q", searched.sorted())
		}
	})
}
