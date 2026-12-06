package runner

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// A temporal fault's TLC run checks its property alone, with no invariant and no deadlock check,
// so whatever invariant TLC names there is that property's implied invariant: each name catches
// the fault. The exact-name rule of a run that checks more is verdict's (QuintSearch).
func TestATemporalFaultRunCatchesWhateverImpliedInvariantTLCNames(t *testing.T) {
	for _, tc := range []struct{ invariant, want string }{
		{"live_S_eventually", verdict.Pass},
		{"eventually", verdict.Pass},
		{"q_temporalProps", verdict.Pass},
		{"live_S_other", verdict.Pass},
		{"live_S_unrelated_S_eventually", verdict.Pass},
		{"main_S_eventually", verdict.Pass},
		{"safety_S_eventually", verdict.Pass},
	} {
		t.Run(tc.invariant, func(t *testing.T) {
			s, m := searchFixture(t)
			m.Properties = []manifest.Property{{Name: "eventually", Kind: "hold", Temporal: true}}
			f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
			f.Violates = "eventually"
			m.Faults = []manifest.Fault{f}
			m.Depths["ci"].Exhaustive.Module = "safety"
			m.Depths["ci"].Exhaustive.TemporalModule = "live"
			calls := 0
			s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
				if c.Args[0] == "git" {
					return checker.Capture(ctx, c)
				}
				if isTranspile(c) {
					return transpiledFrom(t, c)
				}
				calls++
				if tlcSourceOf(t, c) == "fault" {
					return checker.Output{Text: "Error: Invariant " + tc.invariant + " is violated.\n", Code: 1}
				}
				return checker.Output{Text: tlcOK}
			}
			s.runSearchForTest(t, *m, []string{"exhaustive"})
			if calls != 2 || len(s.results.Rows) != 2 || s.results.Rows[0].Verdict.Status != verdict.Pass || s.results.Rows[1].Fault != f.Name || s.results.Rows[1].Verdict.Status != tc.want {
				t.Fatalf("calls=%d rows=%+v", calls, s.results.Rows)
			}
		})
	}
}
