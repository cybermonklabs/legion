package verdict

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

func TestTemporalAlwaysInvariantIsOnlyItsOwnCounterexample(t *testing.T) {
	p := manifest.Property{Name: "noReceiptInAdmitted", Kind: "violate", Temporal: true}
	for _, tc := range []struct {
		name string
		want string
	}{
		{"stall_notice_deep_live_S_noReceiptInAdmitted", Pass},
		{"noReceiptInAdmitted", Pass}, {"q_temporalProps", Pass},
		{"stall_notice_deep_live_S_other", NoResult},
		{"stall_notice_deep_live_S_unrelated_S_noReceiptInAdmitted", NoResult},
		{"other_module_S_noReceiptInAdmitted", NoResult},
		{"other_noReceiptInAdmitted", NoResult}, {"q_inv", NoResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := QuintSearch(checker.Output{Text: "Error: Invariant " + tc.name + " is violated.\n", Code: 1}, p, "stall_notice_deep_live", true, false)
			if got.Status != tc.want || got.Counterexample != (tc.want == Pass) {
				t.Fatal(got)
			}
		})
	}
}

// A run whose config checks the temporal property alone, with no invariant and no deadlock check,
// reports only that property's violations, whatever definition TLC names its implied invariant
// by; a run that may check more keeps the exact names above.
func TestATemporalRunThatChecksItsPropertyAloneOwnsEveryViolation(t *testing.T) {
	p := manifest.Property{Name: "neverThree", Kind: "hold", Temporal: true}
	for _, text := range []string{"Error: Invariant noThree is violated.\n", "Error: Invariant neverThree is violated.\n",
		"Error: Temporal properties were violated.\n", "Error: Temporal property other was violated.\n"} {
		out := checker.Output{Text: text, Code: 12}
		if got := TLCAlone(out, p, "bounded"); got.Status != Fail || !got.Counterexample || got.Detail != "neverThree was violated" {
			t.Fatalf("alone %q: %+v", text, got)
		}
	}
	shared := QuintSearch(checker.Output{Text: "Error: Invariant noThree is violated.\n", Code: 12}, p, "bounded", true, false)
	if shared.Status != NoResult || shared.Counterexample {
		t.Fatalf("a run that may check more took another definition's name: %+v", shared)
	}
	if clean := TLCAlone(checker.Output{Text: "Model checking completed. No error has been found.\n3 states generated, 3 distinct states found, 0 states left on queue.\n"}, p, "bounded"); clean.Status != Pass {
		t.Fatalf("clean run: %+v", clean)
	}
}

func TestQuintVerdictKeepsWholeExploredCountAndUnknown(t *testing.T) {
	for _, tc := range []struct {
		name, text, problem, unit string
		tlc                       bool
		want                      *uint64
		status                    string
	}{
		{name: "tlc", text: "Model checking completed. No error has been found.\n9 states generated, 5 distinct states found, 0 states left on queue.\n", unit: "states", tlc: true, want: new(uint64(5)), status: Pass},
		{name: "comma count timed out", text: "3,999,999 states generated, 3,081,817 distinct states found, 2,499,999 states left on queue.\n", problem: "timed out", unit: "states", tlc: true, want: new(uint64(3081817)), status: NoResult},
		{name: "comma count complete", text: "Model checking completed. No error has been found.\n4,000,000 states generated, 3,081,817 distinct states found, 0 states left on queue.\n", unit: "states", tlc: true, want: new(uint64(3081817)), status: Pass},
		{name: "last progress", text: "1 distinct states found\n9 distinct states found\n", problem: "timed out", unit: "states", tlc: true, want: new(uint64(9)), status: NoResult},
		{name: "sampled", text: "[ok] No violation found (3ms).\nseen was observed in 2 trace(s) out of 17 explored\n", unit: "samples", want: new(uint64(17)), status: Pass},
		{name: "zero is known", text: "[ok] No violation found (3ms).\nseen was observed in 0 trace(s) out of 0 explored\n", unit: "samples", want: new(uint64(0)), status: Pass},
		{name: "unknown", text: "[violation] Found an issue (3ms).\n ❌ mutex\n", unit: "samples", status: Fail},
		{name: "malformed count", text: "1,23 distinct states found\n", unit: "states", tlc: true, status: NoResult},
		{name: "nothing performed", unit: "states", tlc: true, status: NoResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := QuintSearch(checker.Output{Text: tc.text, Problem: tc.problem}, manifest.Property{Name: "mutex", Kind: "hold"}, "", tc.tlc, false)
			data, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Unit     string
				Explored *uint64
			}
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if v.Status != tc.status || got.Unit != tc.unit || (got.Explored == nil) != (tc.want == nil) || tc.want != nil && *got.Explored != *tc.want {
				t.Fatalf("verdict=%s want=%s %v", data, tc.unit, tc.want)
			}
		})
	}
}

func TestFullSampleFallbackRequiresACompleteNonStoppingRun(t *testing.T) {
	for _, tc := range []struct {
		name, text, problem string
		code                int
		known               bool
	}{
		{name: "complete", text: "[ok] No violation found (3ms).\n", known: true},
		{name: "unreached", text: "[not observed] No trace reached later (3ms).\n", code: 1, known: true},
		{name: "violation", text: "[violation] Found an issue (3ms).\n ❌ mutex\n", code: 1},
		{name: "stopping observation", text: "[observed] Observed first, which stopped the run (3ms).\n[not observed] No trace reached later (3ms).\n", code: 1},
		{name: "incomplete", text: "[ok] No violation found (3ms).\n", problem: "timed out", code: -1},
		{name: "malformed", text: "No checks performed.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := QuintSearch(checker.Output{Text: tc.text, Problem: tc.problem, Code: tc.code}, manifest.Property{Name: "mutex", Kind: "hold"}, "", false, false, "7")
			if (v.Explored != nil) != tc.known || tc.known && *v.Explored != 7 {
				t.Fatalf("%+v", v)
			}
		})
	}
}
