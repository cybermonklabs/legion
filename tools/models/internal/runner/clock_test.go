package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

// overlapFixture is a Quint model with one check in each of the test, simulate, exhaustive and
// go-tests stages.
func overlapFixture(t *testing.T) (*session, *manifest.Model) {
	t.Helper()
	s, m := searchFixture(t)
	s.options.Jobs = 4
	m.Depths["ci"].Exhaustive.Workers = "1"
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "agrees", Kind: "hold", GoTest: "comparison"}}
	return s, m
}

// stageOf names the stage a checker command belongs to, or "" for a helper command.
func stageOf(c checker.Command) string {
	switch {
	case isTLC(c):
		return "exhaustive"
	case isTranspile(c), c.Args[0] == "git":
		return ""
	case c.Args[0] == "go":
		if c.Args[1] == "test" && slices.Contains(c.Args, "-json") {
			return "go-tests"
		}
		return ""
	case c.Args[1] == "test":
		return "test"
	case c.Args[1] == "run":
		return "simulate"
	}
	return ""
}

func answer(c checker.Command) checker.Output {
	out := reply(c)
	out.Elapsed = new(time.Millisecond)
	return out
}

func reply(c checker.Command) checker.Output {
	switch {
	case isTranspile(c):
		return checker.Output{Text: transpiled}
	case isTLC(c):
		return checker.Output{Text: tlcOK}
	case c.Args[0] == "go" && c.Args[1] == "list":
		return checker.Output{Text: goPackage + "\n"}
	case c.Args[0] == "go" && slices.Contains(c.Args, "-list"):
		return checker.Output{Text: "TestComp\n"}
	case c.Args[0] == "go":
		return checker.Output{Text: goEvents("TestComp", "pass")}
	case c.Args[1] == "test":
		return checker.Output{Text: "1 passing (2ms)\n"}
	}
	return checker.Output{Text: simOK}
}

// Each stage logs a stamped line to stderr as it starts and ends, and the run keeps when each stage
// and each check ran from the model's beginning, each check's CPU time (its checkers' own, the
// transpile's with the exhaustive check that ran it) and transpile time, and a go test's build
// apart from its run: the test binary's run begins at the start event go test prints once it has
// built it.
func TestStagesAndChecksRecordWhenTheyRan(t *testing.T) {
	stages := []string{"test", "simulate", "exhaustive", "go-tests"}
	s, m := overlapFixture(t)
	var stderr bytes.Buffer
	s.Stderr = &stderr
	took := map[string]time.Duration{"test": time.Second, "simulate": 2 * time.Second, "exhaustive": 3 * time.Second, "go-tests": 5 * time.Second}
	const built, transpileCPU = 4 * time.Second, 200 * time.Millisecond
	var began time.Time
	synctest.Test(t, func(t *testing.T) {
		began = time.Now()
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			stage := stageOf(c)
			if stage == "" {
				out := answer(c)
				if isTranspile(c) {
					out.CPU = new(transpileCPU)
				}
				return out
			}
			started := time.Now()
			time.Sleep(took[stage])
			out := answer(c)
			// Each checker used half its time on the CPU: the rest it waited.
			out.Started, out.Elapsed, out.CPU = started, new(took[stage]), new(took[stage]/2)
			if stage == "go-tests" {
				var text strings.Builder
				for line := range strings.Lines(out.Text) {
					var event map[string]any
					if err := json.Unmarshal([]byte(line), &event); err != nil {
						t.Fatal(err)
					}
					if event["Action"] == "start" {
						event["Time"] = started.Add(built).Format(time.RFC3339Nano)
					}
					encoded, _ := json.Marshal(event)
					text.Write(append(encoded, '\n'))
				}
				out.Text = text.String()
			}
			return out
		}
		s.runSearchForTest(t, *m, stages)
	})
	if got := s.results.Began[m.ID]; !got.Equal(began) {
		t.Fatalf("began %v, want %v", got, began)
	}
	spans := map[string]report.Span{}
	for _, stage := range s.results.Stages[m.ID] {
		spans[stage.Name] = stage.At
	}
	for _, stage := range stages {
		want := report.Span{Start: began, End: began.Add(took[stage])}
		if spans[stage] != want {
			t.Errorf("stage %s ran %v, want %v", stage, spans[stage], want)
		}
		end := began.Add(took[stage]).UTC().Format("15:04:05.000Z")
		for _, line := range []string{
			"models: fixture: stage " + stage + " started at " + began.UTC().Format("15:04:05.000Z") + " (+0.0s)\n",
			"models: fixture: stage " + stage + " ended at " + end + " (+" + seconds(took[stage]) + "s, " + seconds(took[stage]) + "s wall)\n",
		} {
			if !strings.Contains(stderr.String(), line) {
				t.Errorf("stderr holds no %q:\n%s", line, &stderr)
			}
		}
	}
	if len(spans) != len(stages) {
		t.Errorf("stages %v, want %v", spans, stages)
	}
	for _, timing := range s.results.Timings[m.ID] {
		stage := strings.Fields(timing.Label)[0]
		if want := (report.Span{Start: began, End: began.Add(took[stage])}); timing.At != want {
			t.Errorf("%s ran %v, want %v", timing.Label, timing.At, want)
		}
		if want := (stage == "go-tests"); (timing.Go != nil) != want || want && *timing.Go != (report.GoTime{Build: built, Run: took[stage] - built}) {
			t.Errorf("%s: go time %+v", timing.Label, timing.Go)
		}
		// The transpile's CPU belongs to the check that ran it, as its time does.
		wantCPU := took[stage] / 2
		if stage == "exhaustive" {
			wantCPU += transpileCPU
			if timing.Transpile == nil || *timing.Transpile != time.Millisecond {
				t.Errorf("%s: transpile %v, want the transpile's 1ms", timing.Label, timing.Transpile)
			}
		} else if timing.Transpile != nil {
			t.Errorf("%s: transpile %v, want none", timing.Label, *timing.Transpile)
		}
		if timing.CPU == nil || *timing.CPU != wantCPU {
			t.Errorf("%s: cpu %v, want %v", timing.Label, timing.CPU, wantCPU)
		}
	}
	s.results.Models = []selection.Model{selected(*m, stages...)}
	summary := s.results.Summary()
	for _, want := range []string{
		"  - stage go-tests, +0.0s to +5.0s (5.0s wall)\n",
		"  - go-tests (run=TestComp): 5.0s (cpu 2.5s; build 4.0s, run 1.0s), +0.0s to +5.0s (5.0s wall)\n",
		"  - exhaustive (hold workers=1 heap=2G): 3.0s (cpu 1.7s; transpile 0.0s), +0.0s to +3.0s (3.0s wall)\n",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary holds no %q:\n%s", want, summary)
		}
	}
}

func seconds(d time.Duration) string { return fmt.Sprintf("%.1f", d.Seconds()) }

// goTime splits a go test's time at the start event, and gives nothing for a command that never
// started, printed no start event (as a build the limit stopped), failed to build, or timed its
// start outside the span the command was measured over.
func TestGoTimeSplitsAtTheStartEvent(t *testing.T) {
	started := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	elapsed := 10 * time.Second
	start := `{"Time":"2026-12-01T09:00:07.5Z","Action":"start","Package":"example.com/checks"}` + "\n"
	// go prints the package's start event after a failed build too, and then no binary runs.
	buildFailed := `{"ImportPath":"example.com/checks [example.com/checks.test]","Action":"build-output","Output":"# example.com/checks\n"}` + "\n" +
		`{"ImportPath":"example.com/checks [example.com/checks.test]","Action":"build-fail"}` + "\n" + start +
		`{"Time":"2026-12-01T09:00:07.5Z","Action":"fail","Package":"example.com/checks","Elapsed":0,"FailedBuild":"example.com/checks [example.com/checks.test]"}` + "\n"
	before := `{"Time":"2026-12-01T08:59:50Z","Action":"start","Package":"example.com/checks"}` + "\n"
	after := `{"Time":"2026-12-01T09:00:30Z","Action":"start","Package":"example.com/checks"}` + "\n"
	for _, tc := range []struct {
		name string
		out  checker.Output
		want *report.GoTime
	}{
		{"built then ran", checker.Output{Text: "go: downloading x\n" + start, Started: started, Elapsed: &elapsed}, &report.GoTime{Build: 7500 * time.Millisecond, Run: 2500 * time.Millisecond}},
		{"stopped while it built", checker.Output{Text: "", Started: started, Elapsed: &elapsed}, nil},
		{"never started", checker.Output{Text: start}, nil},
		{"build failed", checker.Output{Text: buildFailed, Code: 1, Started: started, Elapsed: &elapsed}, nil},
		{"start before the command", checker.Output{Text: before, Started: started, Elapsed: &elapsed}, nil},
		{"start after the command ended", checker.Output{Text: after, Started: started, Elapsed: &elapsed}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := goTime(tc.out)
			if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
				t.Fatalf("goTime = %+v, want %+v", got, tc.want)
			}
		})
	}
}
