package report

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

// The summary gives each stage's and each check's start and end from the model's beginning, each
// check's CPU time and an exhaustive check's transpile beside its time, a go test's build apart
// from its run, and the model's total CPU; a check with nothing measured gives its time alone.
func TestSummaryGivesStageAndCheckSpans(t *testing.T) {
	r := fixture()
	began := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	at := func(start, end float64) Span {
		return Span{began.Add(time.Duration(start * float64(time.Second))), began.Add(time.Duration(end * float64(time.Second)))}
	}
	seconds := func(s float64) *time.Duration { return new(time.Duration(s * float64(time.Second))) }
	r.Began = map[string]time.Time{"fixture": began}
	r.Stages = map[string][]Stage{"fixture": {{"typecheck", at(0, 1.5)}, {"go-tests", at(1.5, 61.5)}}}
	typecheck, goTest, tlc, untimed := 1500*time.Millisecond, 60*time.Second, 30*time.Second, 2*time.Second
	split := &GoTime{Build: 45 * time.Second, Run: 15 * time.Second}
	r.Time("fixture", "typecheck", "main=m.qnt", &typecheck, Usage{At: at(0, 1.5), CPU: seconds(1.2)})
	r.Time("fixture", "go-tests", "run=^TestComp$", &goTest, Usage{At: at(1.5, 61.5), CPU: seconds(80), Go: split})
	r.Time("fixture", "exhaustive", "hold", &tlc, Usage{At: at(1.5, 31.5), CPU: seconds(28.5), Transpile: seconds(9)})
	r.Time("fixture", "simulate", "", &untimed, Usage{})
	row := result("good", "go-tests", verdict.Pass, &goTest)
	row.Go = split
	r.Rows = []Row{row}
	want := "- `fixture`: 93.5s total checker time, 109.7s checker CPU.\n" +
		"  - stage typecheck, +0.0s to +1.5s (1.5s wall)\n" +
		"  - stage go-tests, +1.5s to +61.5s (60.0s wall)\n" +
		"  - typecheck (main=m.qnt): 1.5s (cpu 1.2s), +0.0s to +1.5s (1.5s wall)\n" +
		"  - go-tests (run=^TestComp$): 60.0s (cpu 80.0s; build 45.0s, run 15.0s), +1.5s to +61.5s (60.0s wall)\n" +
		"  - exhaustive (hold): 30.0s (cpu 28.5s; transpile 9.0s), +1.5s to +31.5s (30.0s wall)\n" +
		"  - simulate: 2.0s\n"
	if summary := r.Summary(); !strings.Contains(summary, want) {
		t.Fatalf("summary:\n%s\nwant it to hold:\n%s", summary, want)
	}
	if line := row.Line(); !strings.HasSuffix(line, "; time=60.0s; build=45.0s; run=15.0s]") {
		t.Fatal(line)
	}
}
