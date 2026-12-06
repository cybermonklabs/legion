package runner

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
)

// observationFixture plants a fault on mutex whose additional observations are guard, which must
// hold, and other, from anyInit, which the fault may violate. Every property holds unpatched.
func observationFixture(t *testing.T) (*session, *manifest.Model) {
	t.Helper()
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "guard", Kind: "hold"},
		{Name: "other", Kind: "hold", Stage: "exhaustive", Quint: manifest.Invocation{Init: "anyInit"}}}
	f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
	f.Violates = "mutex"
	f.Checks = []manifest.Check{{Property: "guard", Stage: "exhaustive"}, {Property: "other", Stage: "exhaustive", CoViolation: "the patch also frees other"}}
	m.Faults = []manifest.Fault{f}
	return s, m
}

// observationTLC answers each TLC run by the tree and selectors it checks: broken names what the
// fault tree violates, besides mutex, and timedOut the check that the fault tree runs out of time on.
func observationTLC(t *testing.T, broken, timesOut string, runs *[]string) checker.Run {
	return func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if isTranspile(c) {
			out := transpiledFrom(t, c)
			out.Text = strings.Replace(out.Text, "source: ", "source: "+selectorsOf(c)+" ", 1)
			return out
		}
		source, op := tlcSourceOf(t, c), tlcCheckOf(t, c)
		*runs = append(*runs, source+": "+op)
		fault := strings.HasSuffix(source, " fault")
		switch {
		case fault && op == "q_inv == "+timesOut:
			return timedOut(c)
		case fault && (op == "q_inv == mutex" || op == "q_inv == "+broken):
			return checker.Output{Text: tlcBad, Code: 12}
		}
		return checker.Output{Text: tlcOK}
	}
}

func rowsOf(rows []report.Row) []string {
	var out []string
	for _, row := range rows {
		out = append(out, row.Property+" "+row.Fault+" "+row.Verdict.Status+" "+row.Verdict.Detail)
	}
	return out
}

// A fault's additional observations run in its one patched tree, each as its property's own check
// with that property's selectors: a must-hold observation keeps its property's verdict, so a
// counterexample fails it however the primary fared, and a permitted co-violation passes either
// way and says which it saw. A timeout is no result, never an allowed co-violation.
func TestFaultObservationsKeepTheirPropertysVerdict(t *testing.T) {
	for _, tc := range []struct {
		name, broken, timesOut string
		exit                   int
		guard, other           string
	}{
		{"clean", "", "", 0, "guard planted PASS holds under the fault: no violation of guard found",
			"other planted PASS co-violation not observed: no violation of other found (permitted: the patch also frees other)"},
		{"permitted violation", "other", "", 0, "guard planted PASS holds under the fault: no violation of guard found",
			"other planted PASS co-violation observed: the patch also frees other: other was violated"},
		{"unlisted violation", "guard", "", 1, "guard planted FAIL unlisted violation: guard was violated",
			"other planted PASS co-violation not observed: no violation of other found (permitted: the patch also frees other)"},
		{"permitted timeout", "", "other", 1, "guard planted PASS holds under the fault: no violation of guard found",
			"other planted NORESULT timed out after 1800s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := observationFixture(t)
			var runs []string
			s.Capture = observationTLC(t, tc.broken, tc.timesOut, &runs)
			s.runSearchForTest(t, *m, []string{"exhaustive"})
			want := []string{"mutex  PASS no violation of mutex found", "guard  PASS no violation of guard found", "other  PASS no violation of other found",
				"mutex planted PASS caught: mutex was violated", tc.guard, tc.other}
			if got := rowsOf(s.results.Rows); !slices.Equal(got, want) || s.results.ExitCode() != tc.exit {
				t.Fatalf("exit %d, want %d; rows\n%s\nwant\n%s", s.results.ExitCode(), tc.exit, strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
			// One patched tree, its observations each from their own selectors.
			var faulted []string
			for _, run := range runs {
				if strings.Contains(run, " fault: ") {
					faulted = append(faulted, run)
				}
			}
			if want := []string{"init/step fault: q_inv == mutex", "init/step fault: q_inv == guard", "anyInit/step fault: q_inv == other"}; !slices.Equal(faulted, want) {
				t.Fatalf("fault tree runs %q, want %q", faulted, want)
			}
			if other := s.results.Rows[5]; !strings.HasSuffix(other.Bounds, " init=anyInit step=step") || other.Stage != "exhaustive" {
				t.Fatalf("the observation of other lost its selectors: %s", other.Line())
			}
		})
	}
}

// An observation reads its property's unpatched row in its stage: one that did not pass gives the
// observation no result and runs nothing on the fault tree for it, and one the run does not select
// or a stage the run leaves out gives no result naming why, rather than a dropped row.
func TestFaultObservationNeedsItsPropertysPassingBaseline(t *testing.T) {
	t.Run("failing baseline", func(t *testing.T) {
		s, m := observationFixture(t)
		var runs []string
		tlc := observationTLC(t, "", "", &runs)
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			if isTLC(c) && tlcSourceOf(t, c) == "init/step baseline" && tlcCheckOf(t, c) == "q_inv == mutex /\\ guard" {
				return checker.Output{Text: "Error: Invariant guard is violated.\n", Code: 12}
			}
			return tlc(ctx, c)
		}
		s.runSearchForTest(t, *m, []string{"exhaustive"})
		got := rowsOf(s.results.Rows)
		if len(got) != 6 || got[4] != "guard planted NORESULT unpatched guard did not pass in exhaustive" || slices.Contains(runs, "init/step fault: q_inv == guard") {
			t.Fatalf("rows\n%s\nruns %q", strings.Join(got, "\n"), runs)
		}
	})
	t.Run("unselected property", func(t *testing.T) {
		s, m := observationFixture(t)
		var runs []string
		s.Capture = observationTLC(t, "", "", &runs)
		model := selected(*m, "exhaustive")
		model.Properties = model.Properties[:2] // As --property mutex --property guard selects them.
		s.model(t.Context(), model, nil)
		got := rowsOf(s.results.Rows)
		want := "other planted NORESULT the run checks other at no stage, so the fault's observation of it has no unpatched row to stand on"
		if len(got) != 5 || got[4] != want || s.results.ExitCode() != 1 {
			t.Fatalf("rows\n%s\nwant last %q", strings.Join(got, "\n"), want)
		}
	})
}

// A fault module's witness decides a fault's primary detection, never its observations: the fault's
// patched tree still runs each observation, and an unlisted violation there fails the run.
func TestFaultModuleWitnessDoesNotDecideAFaultsObservations(t *testing.T) {
	s, m := faultModuleFixture(t)
	m.Faults[0].Checks = []manifest.Check{{Property: "exclusive", Stage: "simulate"}}
	var observed []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		switch {
		case c.Args[0] == "git":
			return checker.Capture(ctx, c)
		case isFaultModuleCall(c):
			return checker.Output{Text: "[ok] No violation found (3ms).\ncaught_no_guard was observed in 2 trace(s) out of 10000 explored (0.02%)\ncaught_double_enter was observed in 5 trace(s) out of 10000 explored (0.05%)\n"}
		}
		if source := sourceOf(t, c); source != "baseline" {
			observed = append(observed, source+" "+strings.Join(c.Args[len(c.Args)-1:], " "))
			return checker.Output{Text: "[violation] Found an issue (3ms).\n❌ exclusive\n", Code: 1}
		}
		return checker.Output{Text: simOK}
	}
	s.runSearchForTest(t, *m, []string{"simulate"})
	got := rowsOf(faultRows(s.results.Rows))
	want := []string{"mutex no-guard PASS caught: observed caught_no_guard", "exclusive double-enter PASS caught: observed caught_double_enter",
		"exclusive no-guard FAIL unlisted violation: exclusive was violated"}
	if !slices.Equal(got, want) || s.results.ExitCode() != 1 || !slices.Equal(observed, []string{"no-guard --invariant=exclusive"}) {
		t.Fatalf("observed %q; exit %d; rows\n%s\nwant\n%s", observed, s.results.ExitCode(), strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A primary detection that the simulator makes settles no exhaustive observation: the observation
// still runs in TLC on the patched tree, and its unlisted violation fails the run.
func TestSimulatedPrimaryHitDoesNotSettleAnExhaustiveObservation(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "guard", Kind: "hold", Stage: "exhaustive"}}
	f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
	f.Violates, f.Stage = "mutex", "simulate"
	f.Checks = []manifest.Check{{Property: "guard", Stage: "exhaustive"}}
	m.Faults = []manifest.Fault{f}
	var faulted []string
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		switch {
		case c.Args[0] == "git":
			return checker.Capture(ctx, c)
		case isTranspile(c):
			return transpiledFrom(t, c)
		}
		if sourceOf(t, c) == "baseline" {
			if isTLC(c) {
				return checker.Output{Text: tlcOK}
			}
			return checker.Output{Text: simOK}
		}
		faulted = append(faulted, describe(t, c))
		if isTLC(c) {
			return checker.Output{Text: tlcBad, Code: 12}
		}
		return checker.Output{Text: "[violation] Found an issue (3ms).\n❌ mutex\n", Code: 1}
	}
	s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
	got := rowsOf(faultRows(s.results.Rows))
	want := []string{"mutex planted PASS caught: mutex was violated", "guard planted FAIL unlisted violation: guard was violated"}
	if !slices.Equal(got, want) || s.results.ExitCode() != 1 || len(faulted) != 2 || !strings.HasPrefix(faulted[1], "tlc main q_inv == guard") {
		t.Fatalf("fault tree checks %q; exit %d; rows\n%s\nwant\n%s", faulted, s.results.ExitCode(), strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A fault the run does not run, as a --stage that leaves out every stage checking it, gives its own
// NOTRUN row and no row for its observations, so such a run exits 3, not 1.
func TestAFaultTheRunDoesNotRunGivesNoObservationRows(t *testing.T) {
	s, m := observationFixture(t)
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		t.Fatalf("a checker ran: %v", c.Args)
		return checker.Output{}
	}
	s.model(t.Context(), selected(*m, "go-tests"), nil)
	got := rowsOf(s.results.Rows)
	if want := []string{"mutex planted NOTRUN fault requires exhaustive"}; !slices.Equal(got, want) || s.results.ExitCode() != 3 {
		t.Fatalf("exit %d; rows %q, want %q", s.results.ExitCode(), got, want)
	}
}

// tlcAlwaysViolated is real TLC output (a build Job, 2026-12-05) for `PROPERTY q_temporalProps`,
// where q_temporalProps is neverThree and neverThree is always(noThree): TLC checks the []P
// conjunct as an implied invariant and names it by the definition it unfolds to, noThree.
const tlcAlwaysViolated = "Error: Invariant noThree is violated.\nError: The behavior up to this point is:\nState 1: <Initial predicate>\nx = 0\n\n" +
	"State 2: <:= line 34, col 9 to line 34, col 25 of module bounded>\nx = 3\n\n2 states generated, 2 distinct states found, 0 states left on queue.\n"

// A temporal property's TLC run checks that property alone, with no invariant and no deadlock
// check, so the violation TLC names by an inner definition is the property's own: its own row
// fails, a must-hold observation of it is an unlisted violation, and a permitted one is observed.
func TestATemporalViolationNamedByItsInnerDefinitionIsTheProperty(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		unpatched    bool
		exit         int
		want         []string
	}{
		{"its own row", "", true, 1, []string{"mutex  PASS no violation of mutex found", "neverThree  FAIL neverThree was violated",
			"mutex planted PASS caught: mutex was violated", "neverThree planted NORESULT unpatched neverThree did not pass in exhaustive"}},
		{"a must-hold observation", "", false, 1, []string{"mutex  PASS no violation of mutex found", "neverThree  PASS no violation of neverThree found",
			"mutex planted PASS caught: mutex was violated", "neverThree planted FAIL unlisted violation: neverThree was violated"}},
		{"a permitted observation", "the patch reaches 3", false, 0, []string{"mutex  PASS no violation of mutex found", "neverThree  PASS no violation of neverThree found",
			"mutex planted PASS caught: mutex was violated", "neverThree planted PASS co-violation observed: the patch reaches 3: neverThree was violated"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m := searchFixture(t)
			m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "neverThree", Kind: "hold", Temporal: true}}
			f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
			f.Violates = "mutex"
			f.Checks = []manifest.Check{{Property: "neverThree", Stage: "exhaustive", CoViolation: tc.reason}}
			m.Faults = []manifest.Fault{f}
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				switch {
				case c.Args[0] == "git":
					return checker.Capture(ctx, c)
				case isTranspile(c):
					return transpiledFrom(t, c)
				}
				fault := tlcSourceOf(t, c) == "fault"
				switch op := tlcCheckOf(t, c); {
				case op == "q_temporalProps == neverThree" && (fault || tc.unpatched):
					if config := tlcConfigOf(t, c); config != "INIT q_init\nNEXT q_step\nPROPERTY q_temporalProps\n" {
						t.Fatalf("the temporal run's config checks more than its one property:\n%s", config)
					}
					return checker.Output{Text: tlcAlwaysViolated, Code: 12}
				case op == "q_inv == mutex" && fault:
					return checker.Output{Text: tlcBad, Code: 12}
				}
				return checker.Output{Text: tlcOK}
			}
			s.runSearchForTest(t, *m, []string{"exhaustive"})
			if got := rowsOf(s.results.Rows); !slices.Equal(got, tc.want) || s.results.ExitCode() != tc.exit {
				t.Fatalf("exit %d, want %d; rows\n%s\nwant\n%s", s.results.ExitCode(), tc.exit, strings.Join(got, "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}
