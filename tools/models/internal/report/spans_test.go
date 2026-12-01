package report

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// The summary gives each stage's and each check's start and end from the model's beginning, and a
// go test's build apart from its run; a check with no span gives its time alone.
func TestSummaryGivesStageAndCheckSpans(t *testing.T) {
	r := fixture()
	began := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	at := func(start, end float64) Span {
		return Span{began.Add(time.Duration(start * float64(time.Second))), began.Add(time.Duration(end * float64(time.Second)))}
	}
	r.Began = map[string]time.Time{"fixture": began}
	r.Stages = map[string][]Stage{"fixture": {{"typecheck", at(0, 1.5)}, {"go-tests", at(1.5, 61.5)}}}
	typecheck, goTest, untimed := 1500*time.Millisecond, 60*time.Second, 2*time.Second
	split := &GoTime{Build: 45 * time.Second, Run: 15 * time.Second}
	r.Time("fixture", "typecheck", "main=m.qnt", &typecheck, at(0, 1.5), nil)
	r.Time("fixture", "go-tests", "run=^TestComp$", &goTest, at(1.5, 61.5), split)
	r.Time("fixture", "simulate", "", &untimed, Span{}, nil)
	row := result("good", "go-tests", verdict.Pass, &goTest)
	row.Go = split
	r.Rows = []Row{row}
	want := "- `fixture`: 63.5s total checker time.\n" +
		"  - stage typecheck, +0.0s to +1.5s (1.5s wall)\n" +
		"  - stage go-tests, +1.5s to +61.5s (60.0s wall)\n" +
		"  - typecheck (main=m.qnt): 1.5s, +0.0s to +1.5s (1.5s wall)\n" +
		"  - go-tests (run=^TestComp$): 60.0s (build 45.0s, run 15.0s), +1.5s to +61.5s (60.0s wall)\n" +
		"  - simulate: 2.0s\n"
	if summary := r.Summary(); !strings.Contains(summary, want) {
		t.Fatalf("summary:\n%s\nwant it to hold:\n%s", summary, want)
	}
	if line := row.Line(); !strings.HasSuffix(line, "; time=60.0s; build=45.0s; run=15.0s]") {
		t.Fatal(line)
	}
}
