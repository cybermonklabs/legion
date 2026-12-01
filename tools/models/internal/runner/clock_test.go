package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
)

// Each stage logs a stamped line to stderr as it starts and ends, and the run keeps when each stage
// and each check ran from the model's beginning, and a go test's build apart from its run: the
// test binary's run begins at the start event go test prints once it has built it.
func TestStagesAndChecksRecordWhenTheyRan(t *testing.T) {
	stages := []string{"test", "simulate", "exhaustive", "go-tests"}
	s, m := overlapFixture(t, 4, "1")
	var stderr bytes.Buffer
	s.Stderr = &stderr
	took := map[string]time.Duration{"test": time.Second, "simulate": 2 * time.Second, "exhaustive": 3 * time.Second, "go-tests": 5 * time.Second}
	const built = 4 * time.Second
	var began time.Time
	synctest.Test(t, func(t *testing.T) {
		began = time.Now()
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			stage := stageOf(c)
			if stage == "" {
				return answer(c)
			}
			started := time.Now()
			time.Sleep(took[stage])
			out := answer(c)
			out.Started, out.Elapsed = started, new(took[stage])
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
	}
	s.results.Models = []selection.Model{selected(*m, stages...)}
	summary := s.results.Summary()
	for _, want := range []string{
		"  - stage go-tests, +0.0s to +5.0s (5.0s wall)\n",
		"  - go-tests (run=TestComp): 5.0s (build 4.0s, run 1.0s), +0.0s to +5.0s (5.0s wall)\n",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary holds no %q:\n%s", want, summary)
		}
	}
}

func seconds(d time.Duration) string { return fmt.Sprintf("%.1f", d.Seconds()) }

// goTime splits a go test's time at the start event, and gives nothing for a command that never
// started or printed none, as a build the limit stopped does.
func TestGoTimeSplitsAtTheStartEvent(t *testing.T) {
	started := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	elapsed := 10 * time.Second
	start := `{"Time":"2026-12-01T09:00:07.5Z","Action":"start","Package":"example.com/checks"}` + "\n"
	for _, tc := range []struct {
		name string
		out  checker.Output
		want *report.GoTime
	}{
		{"built then ran", checker.Output{Text: "go: downloading x\n" + start, Started: started, Elapsed: &elapsed}, &report.GoTime{Build: 7500 * time.Millisecond, Run: 2500 * time.Millisecond}},
		{"stopped while it built", checker.Output{Text: "", Started: started, Elapsed: &elapsed}, nil},
		{"never started", checker.Output{Text: start}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := goTime(tc.out)
			if (got == nil) != (tc.want == nil) || got != nil && *got != *tc.want {
				t.Fatalf("goTime = %+v, want %+v", got, tc.want)
			}
		})
	}
}
