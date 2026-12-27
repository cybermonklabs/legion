package verdict

import (
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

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

func TestTemporalInvariantAliasesRetainToolFailurePriority(t *testing.T) {
	prop := manifest.Property{Name: "P0", Kind: "hold", Temporal: true}
	for _, tc := range []struct {
		name string
		out  checker.Output
		want string
	}{
		{"selected alias", checker.Output{Text: "Error: Invariant S_P0 is violated.\n", Code: 12}, Fail},
		{"effective module", checker.Output{Text: "Error: Invariant marks_S_P0 is violated.\n", Code: 12}, Fail},
		{"other property", checker.Output{Text: "Error: Invariant S_P1 is violated.\n", Code: 12}, NoResult},
		{"wrong module", checker.Output{Text: "Error: Invariant other_S_P0 is violated.\n", Code: 12}, NoResult},
		{"nested suffix", checker.Output{Text: "Error: Invariant S_nested_S_P0 is violated.\n", Code: 12}, NoResult},
		{"interrupted", checker.Output{Text: "Error: Invariant S_P0 is violated.\n", Code: -1, Problem: checker.Interrupted}, NoResult},
		{"fetching tool", checker.Output{Text: "Downloading Apalache\nError: Invariant S_P0 is violated.\n", Code: 12}, NoResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := QuintSearch(tc.out, prop, "marks", true, false)
			if got.Status != tc.want || got.Counterexample != (tc.want == Fail) {
				t.Fatalf("property verdict = %+v, want %s", got, tc.want)
			}
			wantFault := tc.want
			if wantFault == Fail {
				wantFault = Pass
			}
			if fault := Fault(got); fault.Status != wantFault {
				t.Fatalf("fault verdict = %+v, want %s", fault, wantFault)
			}
		})
	}
	plain := prop
	plain.Temporal = false
	out := checker.Output{Text: "Error: Invariant S_P0 is violated.\n", Code: 12}
	if got := QuintSearch(out, plain, "marks", true, false); got.Status != NoResult || got.Counterexample {
		t.Fatalf("a temporal alias changed non-temporal attribution: %+v", got)
	}
}
