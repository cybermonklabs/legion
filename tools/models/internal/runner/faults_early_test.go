package runner

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/report"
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

// Each check of a fault is metered on its own, from its own start: the simulator's and TLC's rows
// of one fault each have their own CPU, only TLC's has the transpile of the patched tree, and a Go
// fault's check starts once the Go stage it waited for has ended.
func TestEachFaultCheckIsMeteredFromItsOwnStart(t *testing.T) {
	s, m := overlapFixture(t, 4, "1")
	planted := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
	planted.Violates = "mutex"
	broken := faultPatch(t, s, "broken", "source/logic.go", "baseline", "broken")
	broken.Violates = "agrees"
	m.Faults = []manifest.Fault{planted, broken}
	const goTest = 10 * time.Minute
	cpu := map[string]time.Duration{"simulate": time.Second, "exhaustive": 2 * time.Second, "go-tests": 3 * time.Second}
	const transpileCPU = 300 * time.Millisecond
	var goEnded time.Time
	synctest.Test(t, func(t *testing.T) {
		goTests := 0
		s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
			if c.Args[0] == "git" {
				return checker.Capture(ctx, c)
			}
			out := answer(c)
			if isTranspile(c) {
				out.CPU = new(transpileCPU)
				return out
			}
			stage := stageOf(c)
			if stage == "go-tests" {
				if goTests++; goTests == 1 { // The baseline's; the fault's follows the Go stage.
					time.Sleep(goTest)
					goEnded = time.Now()
				}
			}
			if stage != "" {
				out.CPU = new(cpu[stage])
			}
			return out
		}
		s.runSearchForTest(t, *m, []string{"simulate", "exhaustive", "go-tests"})
	})
	timings := map[string]report.Timing{}
	for _, timing := range s.results.Timings[m.ID] {
		check, _, _ := strings.Cut(timing.Label, " (")
		timings[check] = timing
	}
	value := func(d *time.Duration) time.Duration {
		if d == nil {
			return 0
		}
		return *d
	}
	sim, tlc, goFault := timings["simulate fault planted"], timings["exhaustive fault planted"], timings["go-tests fault broken"]
	if value(sim.CPU) != cpu["simulate"] || sim.Transpile != nil || value(tlc.CPU) != cpu["exhaustive"]+transpileCPU || value(tlc.Transpile) != time.Millisecond {
		t.Errorf("simulation fault check: cpu %v transpile %v; TLC fault check: cpu %v transpile %v; want %v and none, %v and 1ms",
			value(sim.CPU), value(sim.Transpile), value(tlc.CPU), value(tlc.Transpile), cpu["simulate"], cpu["exhaustive"]+transpileCPU)
	}
	if goFault.At.Start.IsZero() || goFault.At.Start.Before(goEnded) {
		t.Errorf("the Go fault's check started at %v, before the Go stage ended at %v; timings %+v", goFault.At.Start, goEnded, s.results.Timings[m.ID])
	}
}
