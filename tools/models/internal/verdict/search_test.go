package verdict

import (
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
)

func TestSimulationViolationDecidesOnlyNamedHolds(t *testing.T) {
	props := []manifest.Property{{Name: "first", Kind: "hold"}, {Name: "second", Kind: "hold"}, {Name: "third", Kind: "hold"}}
	out := checker.Output{Text: "An example execution:\r\n[State 0] {}\r[violation] Found an issue (3ms).\r  ❌ second\r  ❌ third\r", Code: 1}
	rows := QuintHolds(out, props, false)
	if len(rows) != 2 {
		t.Fatal(rows)
	}
	for _, name := range []string{"second", "third"} {
		if got := rows[name]; got.Status != Fail || !got.Counterexample || got.Trace != out.Text {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if other := QuintSearch(out, props[0], "", false, true); other.Status != NoResult || other.Counterexample {
		t.Fatal(other)
	}
}

func TestSimulationWitnessCountsDistinguishMissesAndReaches(t *testing.T) {
	props := []manifest.Property{{Name: "first", Kind: "witness"}, {Name: "second", Kind: "witness"}}
	text := "[warning] No violation found, but no trace reached first (2ms).\nObservations:\nfirst was observed in 0 trace(s) out of 30 explored (0.00%)\nsecond was observed in 1 trace(s) out of 30 explored (3.33%)\n"
	if rows := QuintWitnesses(checker.Output{Text: text}, props); len(rows) != 1 || rows["second"].Status != Pass {
		t.Fatal(rows)
	}
	for _, out := range []checker.Output{{Text: text, Code: -9, Problem: "timed out"}, {}} {
		if rows := QuintWitnesses(out, props); len(rows) != 2 || rows["first"].Status != NoResult || rows["second"].Status != NoResult {
			t.Fatal(rows)
		}
	}
}

func TestFaultRequiresCounterexampleOfNamedProperty(t *testing.T) {
	prop := manifest.Property{Name: "first", Kind: "hold"}
	for _, tc := range []struct{ name, text, want string }{
		{"unrelated", "Error: Invariant second is violated.\n", NoResult},
		{"named", "Error: Invariant first is violated.\n", Pass},
		{"combined alias", "Error: Invariant q_inv is violated.\n", Pass},
		{"queue not empty", "Model checking completed. No error has been found.\n5 distinct states found, 1 states left on queue.\n", NoResult},
		{"fetch", "Downloading Apalache\nError: Invariant first is violated.\n", NoResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Fault(QuintSearch(checker.Output{Text: tc.text}, prop, "", true, false)); got.Status != tc.want {
				t.Fatal(got)
			}
		})
	}
}
