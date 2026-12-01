package runner

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

func TestStageBoundHoldsStayInTheirOwnBatches(t *testing.T) {
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "sampleOnly", Kind: "hold", Stage: "simulate"}, {Name: "tlcOnly", Kind: "hold", Stage: "exhaustive"}, {Name: "both", Kind: "hold"}}
	var calls []string
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		at := slices.Index(c.Args, "--main")
		calls = append(calls, c.Args[1]+" "+strings.Join(c.Args[at+2:], " "))
		if c.Args[1] == "verify" {
			return checker.Output{Text: tlcOK}
		}
		return checker.Output{Text: simOK}
	}
	s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
	if want := []string{"run --invariants sampleOnly both", "verify --invariants tlcOnly both"}; !slices.Equal(calls, want) {
		t.Fatalf("calls=%v want=%v", calls, want)
	}
}
