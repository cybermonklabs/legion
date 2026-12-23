package verdict

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
)

// The holds of the agent session model's inductive stage, which inductive-ok, inductive-step and
// inductive-implies list in --invariants.
var agentsessionHolds = []string{"NoLostInput", "OneResultPerCall", "NoSecondStart", "FencedWrites", "CheckpointKeepsPairs",
	"MayHaveRunOnlyWithoutRecord", "NoStartAfterNewerReconcile", "NoStartAfterCancel", "NotStartedOnlyWithoutStart"}

func savedOutput(t *testing.T, name string, code int) checker.Output {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return checker.Output{Text: string(data), Code: code}
}

// Each saved output is a real `quint verify --inductive-invariant` run: proved, failing in an
// initial state (the fixture's control), not inductive (a planted fault), and not implying two
// properties (an invariant without its safety clauses). The row names the phase that failed.
func TestInductiveVerdictNamesPhase(t *testing.T) {
	const notInductive = "IndInv is not inductive: a step from a state where it holds breaks it, so a clause is missing or the protocol broke; the simulate and TLC rows show whether a reachable state breaks a property"
	for _, tc := range []struct {
		name, file, invariant string
		code                  int
		want                  func(hold string) (string, string)
	}{
		{"proved", "inductive-ok.out", "IndInv", 0, func(string) (string, string) {
			return Pass, "proved: IndInv holds initially, every step keeps it, and it implies the property"
		}},
		{"initial state", "inductive-init.out", "mutexInductive", 1, func(string) (string, string) {
			return Fail, "mutexInductive fails in an initial state"
		}},
		{"step", "inductive-step.out", "IndInv", 1, func(string) (string, string) { return Fail, notInductive }},
		{"implication", "inductive-implies.out", "IndInv", 1, func(hold string) (string, string) {
			if hold == "NoLostInput" || hold == "MayHaveRunOnlyWithoutRecord" {
				return Fail, "IndInv does not imply " + hold
			}
			return NoResult, "undecided: the implication check stopped at NoLostInput, MayHaveRunOnlyWithoutRecord"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := savedOutput(t, tc.file, tc.code)
			got := Inductive(out, tc.invariant, agentsessionHolds)
			if len(got) != len(agentsessionHolds) {
				t.Fatalf("%d verdicts, want one for each of the %d holds: %+v", len(got), len(agentsessionHolds), got)
			}
			for _, hold := range agentsessionHolds {
				status, detail := tc.want(hold)
				v := got[hold]
				if v.Status != status || v.Detail != detail {
					t.Errorf("%s: %s %q, want %s %q", hold, v.Status, v.Detail, status, detail)
				}
				if (v.Status == Fail) != (v.Trace == out.Text) {
					t.Errorf("%s: a %s row with trace %t", hold, v.Status, v.Trace != "")
				}
			}
		})
	}
}

// A run that ends without a result is no verdict on the model: a timeout, a Quint error, a fetch.
func TestInductiveWithoutAResultIsNoResult(t *testing.T) {
	ok := savedOutput(t, "inductive-ok.out", 0).Text
	for _, tc := range []struct {
		name   string
		out    checker.Output
		detail string
	}{
		{"timeout", checker.Output{Text: "> [1/3] Checking whether the inductive invariant 'IndInv' holds\n", Code: -1, Problem: "timed out after 240s", Timeout: 240e9}, "timed out after 240s"},
		{"quint error", checker.Output{Text: "error: [QNT404] Name 'IndInv' not found\n", Code: 1}, "no inductive check result (exit 1)"},
		{"ok with an error exit", checker.Output{Text: ok, Code: 1}, "no inductive check result (exit 1)"},
		{"fetch", checker.Output{Text: "Downloading Apalache distribution 0.62.4... done.\n" + ok}, "Quint tried to fetch Apalache"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Inductive(tc.out, "IndInv", []string{"NoLostInput", "NoSecondStart"})
			for _, hold := range []string{"NoLostInput", "NoSecondStart"} {
				if v := got[hold]; v.Status != NoResult || !strings.HasPrefix(v.Detail, tc.detail) {
					t.Errorf("%s: %s %q, want NORESULT %q", hold, v.Status, v.Detail, tc.detail)
				}
			}
		})
	}
	if names := slices.Sorted(maps.Keys(Inductive(checker.Output{Text: ok}, "IndInv", []string{"A"}))); !slices.Equal(names, []string{"A"}) {
		t.Fatalf("verdicts for %v, want the listed hold alone", names)
	}
}

func TestInductivePartRequiresACompletedSolverVerdict(t *testing.T) {
	ok := "[ok] No violation found (20ms).\n"
	for _, tc := range []struct {
		name string
		out  checker.Output
		want string
	}{
		{"proved", checker.Output{Text: ok}, Pass},
		{"no result", checker.Output{}, NoResult},
		{"failed after printing ok", checker.Output{Code: 1, Text: ok}, NoResult},
		{"truncated", checker.Output{Code: -1, Text: ok, Problem: "interrupted"}, NoResult},
		{"counterexample", checker.Output{Code: 1, Text: "[violation] Found an issue (20ms).\nerror: found a counterexample\n"}, Fail},
		{"unapproved tool fetch", checker.Output{Text: "Downloading Apalache distribution 0.62.4... done.\n" + ok}, NoResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if v := InductivePart(tc.out); v.Status != tc.want {
				t.Fatalf("verdict = %+v, want %s", v, tc.want)
			}
		})
	}
}
