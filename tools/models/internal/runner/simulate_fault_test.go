package runner

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

func TestSimulateOnlyFaultIsJudgedBySimulatorAlone(t *testing.T) {
	s, m := searchFixture(t)
	f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
	f.Violates, f.Stage = "mutex", "simulate"
	m.Faults = []manifest.Fault{f}
	m.Depths["ci"].Exhaustive.Module = "other"
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		if isTranspile(c) {
			return transpiledFrom(t, c)
		}
		if isTLC(c) {
			return checker.Output{Text: tlcOK}
		}
		return checker.Output{Text: simOK}
	}
	s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
	var faults int
	for _, row := range s.results.Rows {
		if row.Fault != "" {
			faults++
			if row.Stage != "simulate" || row.Verdict.Status != verdict.Fail {
				t.Fatal(row)
			}
		}
	}
	if faults != 1 {
		t.Fatal(s.results.Rows)
	}
}
