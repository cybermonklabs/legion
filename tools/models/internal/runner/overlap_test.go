package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

// overlapFixture is a Quint model with one check in each of the test, simulate, exhaustive and
// go-tests stages.
func overlapFixture(t *testing.T, jobs int, workers string) (*session, *manifest.Model) {
	t.Helper()
	s, m := searchFixture(t)
	s.options.Jobs = jobs
	m.Depths["ci"].Exhaustive.Workers = json.Number(workers)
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

// The four stages run at once, and finish in the reverse of their order, but the rows, the output
// and the timings keep the stage order.
func TestQuintStagesRunSideBySideAndRecordInStageOrder(t *testing.T) {
	stages := []string{"test", "simulate", "exhaustive", "go-tests"}
	s, m := overlapFixture(t, 4, "1")
	synctest.Test(t, func(t *testing.T) {
		started := map[string]chan struct{}{}
		finished := map[string]chan struct{}{}
		for _, stage := range stages {
			started[stage], finished[stage] = make(chan struct{}), make(chan struct{})
		}
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			stage := stageOf(c)
			if stage == "" {
				return answer(c)
			}
			close(started[stage])
			for _, other := range stages {
				select {
				case <-started[other]:
				case <-time.After(time.Minute):
					return checker.Output{Code: -1, Problem: "the stages ran one after another"}
				}
			}
			// Each stage ends after the stage listed after it.
			if i := slices.Index(stages, stage); i+1 < len(stages) {
				<-finished[stages[i+1]]
			}
			defer close(finished[stage])
			return answer(c)
		}
		s.runSearchForTest(t, *m, stages)
	})
	var got []string
	for _, row := range s.results.Rows {
		got = append(got, row.Stage)
		if row.Verdict.Status != verdict.Pass {
			t.Errorf("%s: %+v", row.Stage, row.Verdict)
		}
	}
	if !slices.Equal(got, stages) {
		t.Fatalf("rows in stages %q, want %q", got, stages)
	}
	var printed []string
	for line := range strings.Lines(fmt.Sprint(s.Stdout)) {
		for _, stage := range stages {
			if strings.Contains(line, " "+stage+":") {
				printed = append(printed, stage)
			}
		}
	}
	if !slices.Equal(printed, stages) {
		t.Fatalf("printed stages %q, want %q", printed, stages)
	}
	var timed []string
	for _, timing := range s.results.Timings[m.ID] {
		timed = append(timed, strings.Fields(timing.Label)[0])
	}
	if want := []string{"test", "simulate", "exhaustive", "go-tests"}; !slices.Equal(timed, want) {
		t.Fatalf("timings %q, want %q", timed, want)
	}
}

// Every stage draws on the one --jobs pool: checkers of different stages run at once, a TLC run
// takes as many slots as it has workers, and the checkers never take more than --jobs.
func TestStagesShareTheJobsSlots(t *testing.T) {
	s, m := overlapFixture(t, 2, "2")
	var mu sync.Mutex
	active, running, peakSlots, peakRunning := 0, 0, 0, 0
	synctest.Test(t, func(t *testing.T) {
		s.Capture = func(_ context.Context, c checker.Command) checker.Output {
			weight := 1
			if isTLC(c) {
				weight = 2
			}
			mu.Lock()
			active += weight
			running++
			peakSlots, peakRunning = max(peakSlots, active), max(peakRunning, running)
			mu.Unlock()
			time.Sleep(time.Second)
			mu.Lock()
			active -= weight
			running--
			mu.Unlock()
			return answer(c)
		}
		s.runSearchForTest(t, *m, []string{"test", "simulate", "exhaustive", "go-tests"})
	})
	if len(s.results.Rows) != 4 || s.results.ExitCode() != 0 {
		t.Fatal(s.results.Rows)
	}
	if peakSlots > 2 || peakRunning != 2 {
		t.Fatalf("peak slots %d (want at most --jobs 2), peak checkers %d (want 2 at once)", peakSlots, peakRunning)
	}
}
