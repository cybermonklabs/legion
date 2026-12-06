package runner

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
)

const (
	continuedCommit = "0123456789abcdef0123456789abcdef01234567"
	tlcRunDir       = "26-12-06-10-00-00.000"
)

// argAfterFlag is the argument after flag in a command, or "".
func argAfterFlag(c checker.Command, flag string) string {
	if i := slices.Index(c.Args, flag); i >= 0 && i+1 < len(c.Args) {
		return c.Args[i+1]
	}
	return ""
}

// runContinued runs the row of mutex, a hold, and live, a temporal property, with the store at dir.
func runContinued(t *testing.T, dir string, deadline time.Time, tlc checker.Run) []report.Row {
	t.Helper()
	s, m := searchFixture(t)
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "live", Kind: "hold", Temporal: true}}
	ck, err := OpenCheckpoints(dir, "fixture", "ci", "row", continuedCommit, 1, deadline)
	if err != nil {
		t.Fatal(err)
	}
	s.options.Checkpoints = ck
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		if isTranspile(c) {
			return transpiledFrom(t, c)
		}
		return tlc(ctx, c)
	}
	s.runSearchForTest(t, *m, []string{"exhaustive"})
	return s.results.Rows
}

func rowLines(rows []report.Row) []string {
	var lines []string
	for _, row := range rows {
		lines = append(lines, row.Property+" "+row.Verdict.Status+" "+row.Verdict.Detail)
	}
	return lines
}

// A row's TLC run checkpoints every --checkpoint-minutes, and each checkpoint TLC completes is
// copied to the store while TLC is stopped. At the Job's own time the run stops, its row has no
// result and names its continuation, and the store keeps the checkpoint and the time the check
// took. The next Job's run recovers that checkpoint (-recover) within what is left of the check's
// bound, and reads the check that ended in the first Job without running it; a third reads both.
func TestARowContinuesFromItsCheckpointInItsNextJob(t *testing.T) {
	store := t.TempDir()
	var paused, resumed []bool // Whether the store held the checkpoint at each pause and resume.
	copied := func() bool {
		matches, _ := filepath.Glob(filepath.Join(store, "checks", "*", "g1", tlcRunDir, "queue.chkpt"))
		return len(matches) == 1
	}
	rows := runContinued(t, store, time.Now().Add(wrapUp+3*time.Second), func(ctx context.Context, c checker.Command) checker.Output {
		if argAfterFlag(c, "-checkpoint") != "1" || slices.Contains(c.Args, "-recover") {
			t.Errorf("a first run without -checkpoint 1, or with -recover: %v", c.Args)
		}
		if tlcCheckOf(t, c) == "q_inv == mutex" {
			return checker.Output{Text: tlcOK, Elapsed: new(2 * time.Second)}
		}
		meta := argAfterFlag(c, "-metadir")
		run := filepath.Join(meta, tlcRunDir)
		file(t, run, "queue.chkpt", "at the checkpoint")
		pause := func() func() {
			paused = append(paused, copied())
			return func() { resumed = append(resumed, copied()) }
		}
		c.Watch("Checkpointing of run "+run, pause)
		c.Watch("Progress(3) at 2026-12-06 10:01:00: 900 states generated (900 s/min), 500 distinct states found, 400 states left on queue.", pause)
		c.Watch("Checkpointing completed at (2026-12-06 10:01:00)", pause)
		file(t, run, "queue.chkpt", "after the checkpoint") // TLC goes on once the copy is made.
		<-ctx.Done()
		return checker.Output{Code: -1, Problem: checker.Interrupted, Elapsed: new(time.Second)}
	})
	continuation := "reached the build Job's own time; row row continues in its next Job, from its TLC checkpoints in " + store +
		" (job fixture --depth ci --row row --commit " + continuedCommit + ")"
	if got := rowLines(rows); !slices.Equal(got, []string{"mutex PASS no violation of mutex found", "live NORESULT " + continuation}) {
		t.Fatalf("first Job's rows\n%s", strings.Join(got, "\n"))
	}
	if !slices.Equal(paused, []bool{false}) || !slices.Equal(resumed, []bool{true}) {
		t.Fatalf("store held the checkpoint at each pause %v and resume %v, want the copy between them", paused, resumed)
	}
	matches, _ := filepath.Glob(filepath.Join(store, "checks", "*", "g1", tlcRunDir, "queue.chkpt"))
	if data, err := os.ReadFile(matches[0]); err != nil || string(data) != "at the checkpoint" {
		t.Fatalf("stored checkpoint %q, %v", data, err)
	}
	var state checkpointRecord
	if err := readJSON(filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(matches[0]))), "checkpoint.json"), &state); err != nil ||
		state.Generation != 1 || state.Run != tlcRunDir || state.States == nil || *state.States != 500 || state.Spent != time.Second {
		t.Fatalf("checkpoint record %+v, %v", state, err)
	}

	var started []string
	rows = runContinued(t, store, time.Time{}, func(_ context.Context, c checker.Command) checker.Output {
		started = append(started, tlcCheckOf(t, c))
		recovered := argAfterFlag(c, "-recover")
		data, err := os.ReadFile(filepath.Join(recovered, "queue.chkpt"))
		if filepath.Base(recovered) != tlcRunDir || filepath.Dir(recovered) != argAfterFlag(c, "-metadir") || err != nil || string(data) != "at the checkpoint" {
			t.Errorf("recovered %q holding %q (%v): %v", recovered, data, err, c.Args)
		}
		if c.Timeout != 30*time.Minute-time.Second {
			t.Errorf("recovered with %v, want what the first Job left of the 1800s bound", c.Timeout)
		}
		return checker.Output{Text: tlcOK, Elapsed: new(time.Second)}
	})
	if got := rowLines(rows); !slices.Equal(started, []string{"q_temporalProps == live"}) || !slices.Equal(got, []string{"mutex PASS no violation of mutex found", "live PASS no violation of live found"}) {
		t.Fatalf("second Job ran %q; rows\n%s", started, strings.Join(got, "\n"))
	}
	if rows[1].Elapsed == nil || *rows[1].Elapsed != 2*time.Second {
		t.Fatalf("the check's time %v, want both Jobs' parts", rows[1].Elapsed)
	}

	rows = runContinued(t, store, time.Time{}, func(_ context.Context, c checker.Command) checker.Output {
		t.Errorf("ran a check that ended in an earlier Job: %v", c.Args)
		return checker.Output{}
	})
	if got := rowLines(rows); !slices.Equal(got, []string{"mutex PASS no violation of mutex found", "live PASS no violation of live found"}) {
		t.Fatalf("third Job's rows\n%s", strings.Join(got, "\n"))
	}
}

// A check's runs in all its row's Jobs share its one bound: mutex, which the first Job stopped
// after its whole bound, times out in the next without running, and live, which the first Job
// never started, runs there.
func TestAContinuedCheckSharesItsBoundAcrossJobs(t *testing.T) {
	store := t.TempDir()
	runContinued(t, store, time.Now().Add(wrapUp+time.Second), func(ctx context.Context, c checker.Command) checker.Output {
		<-ctx.Done()
		return checker.Output{Code: -1, Problem: checker.Interrupted, Elapsed: new(30 * time.Minute)}
	})
	var started []string
	rows := runContinued(t, store, time.Time{}, func(_ context.Context, c checker.Command) checker.Output {
		started = append(started, tlcCheckOf(t, c))
		return checker.Output{Text: tlcOK}
	})
	if got := rowLines(rows); !slices.Equal(started, []string{"q_temporalProps == live"}) ||
		!slices.Equal(got, []string{"mutex NORESULT timed out after 1800s", "live PASS no violation of live found"}) {
		t.Fatalf("started %q; rows\n%s", started, strings.Join(got, "\n"))
	}
}

// A store holds one row's checkpoints at one commit: a run of another row or commit refuses it.
func TestACheckpointStoreHoldsOneRowAtOneCommit(t *testing.T) {
	store := t.TempDir()
	if _, err := OpenCheckpoints(store, "fixture", "deep", "row", continuedCommit, 60, time.Time{}); err != nil {
		t.Fatal(err)
	}
	for _, other := range [][2]string{{"other", continuedCommit}, {"row", strings.Repeat("b", 40)}} {
		_, err := OpenCheckpoints(store, "fixture", "deep", other[0], other[1], 60, time.Time{})
		if err == nil || !strings.Contains(err.Error(), "holds the checkpoints of row row of fixture at deep at commit "+continuedCommit) {
			t.Fatalf("%v: %v", other, err)
		}
	}
}
