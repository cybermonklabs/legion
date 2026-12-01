package runner

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

func TestStageBoundHoldsStayInTheirOwnBatches(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "sampleOnly", Kind: "hold", Stage: "simulate"}, {Name: "tlcOnly", Kind: "hold", Stage: "exhaustive"}, {Name: "both", Kind: "hold"}}
	var calls []string
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if isTranspile(c) {
			return checker.Output{Text: transpiled}
		}
		calls = append(calls, describe(t, c))
		if isTLC(c) {
			return checker.Output{Text: tlcOK}
		}
		return checker.Output{Text: simOK}
	}
	s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
	if want := []string{"run main --invariants sampleOnly both", "tlc main q_inv == tlcOnly /\\ both"}; !slices.Equal(calls, want) {
		t.Fatalf("calls=%v want=%v", calls, want)
	}
}
