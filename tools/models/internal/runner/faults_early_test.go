package runner

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

// A Quint fault needs only its property's search baselines, so it runs beside a Go test that is
// still running, and its row still comes after the Go stage's.
func TestQuintFaultRunsBesideTheGoTests(t *testing.T) {
	s, m := overlapFixture(t, 4, "1")
	f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
	f.Violates = "mutex"
	m.Faults = []manifest.Fault{f}
	const goTest = 10 * time.Minute
	var faultTLC, goEnded time.Time
	synctest.Test(t, func(t *testing.T) {
		tlcRuns := 0
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			switch {
			case c.Args[0] == "git":
				return checker.Capture(ctx, c)
			case isTranspile(c):
				return transpiledFrom(t, c)
			case isTLC(c):
				// The first TLC run is the baseline's; the second, the fault's.
				if tlcRuns++; tlcRuns == 2 {
					faultTLC = time.Now()
				}
			case stageOf(c) == "go-tests":
				time.Sleep(goTest)
				goEnded = time.Now()
			}
			return answer(c)
		}
		s.runSearchForTest(t, *m, []string{"simulate", "exhaustive", "go-tests"})
	})
	if faultTLC.IsZero() || !faultTLC.Before(goEnded) {
		t.Fatalf("the fault's TLC run started at %v, the go test ended at %v: the fault waited for the Go stage", faultTLC, goEnded)
	}
	var stages []string
	for _, row := range s.results.Rows {
		stage := row.Stage
		if row.Fault != "" {
			stage = "fault"
		}
		stages = append(stages, stage)
	}
	// The fault is checked in both stages its property is checked in.
	if want := []string{"simulate", "exhaustive", "go-tests", "fault", "fault"}; !slices.Equal(stages, want) {
		t.Fatalf("rows in %v, want %v", stages, want)
	}
}
