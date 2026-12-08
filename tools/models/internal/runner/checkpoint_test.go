package runner

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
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
	return runContinuedTo(t, dir, deadline, io.Discard, tlc)
}

// runContinuedTo is runContinued that writes the run's notes to stderr.
func runContinuedTo(t *testing.T, dir string, deadline time.Time, stderr io.Writer, tlc checker.Run) []report.Row {
	t.Helper()
	s, m := searchFixture(t)
	s.Stderr = stderr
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

// checkDirs lists each check directory of the store with the names it holds, sorted.
func checkDirs(t *testing.T, store string) map[string][]string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join(store, "checks", "*"))
	if err != nil {
		t.Fatal(err)
	}
	held := map[string][]string{}
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			held[dir] = append(held[dir], entry.Name())
		}
	}
	return held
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
		state.Generation != 1 || state.Run != tlcRunDir || state.States == nil || *state.States != 500 || state.Spent != 0 {
		t.Fatalf("checkpoint record %+v, %v", state, err)
	}
	balance, err := readLedger(filepath.Dir(filepath.Dir(filepath.Dir(matches[0]))), 0, 30*time.Minute)
	if err != nil || balance.measured != time.Second || balance.charged != time.Second || balance.inexact {
		t.Fatalf("checkpoint ledger %+v, %v", balance, err)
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
	// Both checks retain their ledgers. Only live completed a TLC checkpoint,
	// whose record remains after its generation is removed.
	liveDir := filepath.Dir(filepath.Dir(filepath.Dir(matches[0])))
	held := checkDirs(t, store)
	if len(held) != 2 || !slices.Equal(held[liveDir], []string{"checkpoint.json", "done.json", "ledger"}) {
		t.Fatalf("store holds %v; want live's %s with checkpoint.json, done.json and ledger, and no generation", held, liveDir)
	}
	for dir, names := range held {
		if dir != liveDir && !slices.Equal(names, []string{"done.json", "ledger"}) {
			t.Fatalf("store holds %v; want mutex's %s with done.json and ledger", held, dir)
		}
	}

	rows = runContinued(t, store, time.Time{}, func(_ context.Context, c checker.Command) checker.Output {
		t.Errorf("ran a check that ended in an earlier Job: %v", c.Args)
		return checker.Output{}
	})
	if got := rowLines(rows); !slices.Equal(got, []string{"mutex PASS no violation of mutex found", "live PASS no violation of live found"}) {
		t.Fatalf("third Job's rows\n%s", strings.Join(got, "\n"))
	}
}

// A check whose checkpoint cannot be removed once it has ended keeps its result: the run notes the
// failure on standard error, where it notes the store's other failures, and a later Job still
// reads the check's done.json and does not run it. The generation's run directory is made one the
// run cannot empty, which needs a user the file modes bind.
func TestACheckpointThatCannotBeRemovedLeavesTheResultAsItIs(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes a directory whatever its mode, so the removal cannot fail here")
	}
	store := t.TempDir()
	var stderr strings.Builder
	rows := runContinuedTo(t, store, time.Time{}, &stderr, func(_ context.Context, c checker.Command) checker.Output {
		if tlcCheckOf(t, c) == "q_inv == mutex" {
			return checker.Output{Text: tlcOK, Elapsed: new(time.Second)}
		}
		run := filepath.Join(argAfterFlag(c, "-metadir"), tlcRunDir)
		file(t, run, "queue.chkpt", "at the checkpoint")
		pause := func() func() { return func() {} }
		c.Watch("Checkpointing of run "+run, pause)
		c.Watch("Checkpointing completed at (2026-12-06 10:01:00)", pause)
		stored, _ := filepath.Glob(filepath.Join(store, "checks", "*", "g1", tlcRunDir))
		if len(stored) != 1 {
			t.Errorf("stored checkpoints %q", stored)
			return checker.Output{Text: tlcOK, Elapsed: new(time.Second)}
		}
		if err := os.Chmod(stored[0], 0o500); err != nil {
			t.Error(err)
		}
		t.Cleanup(func() { os.Chmod(stored[0], 0o755) })
		return checker.Output{Text: tlcOK, Elapsed: new(time.Second)}
	})
	if got := rowLines(rows); !slices.Equal(got, []string{"mutex PASS no violation of mutex found", "live PASS no violation of live found"}) {
		t.Fatalf("rows\n%s", strings.Join(got, "\n"))
	}
	records, _ := filepath.Glob(filepath.Join(store, "checks", "*", "g1"))
	if len(records) != 1 || !strings.Contains(stderr.String(), "models: cannot remove the checkpoint of q_temporalProps from "+filepath.Dir(records[0])+": ") {
		t.Fatalf("generations %q; standard error:\n%s\nwant the failed removal noted", records, stderr.String())
	}
	rows = runContinued(t, store, time.Time{}, func(_ context.Context, c checker.Command) checker.Output {
		t.Errorf("ran a check that ended in an earlier Job: %v", c.Args)
		return checker.Output{}
	})
	if got := rowLines(rows); !slices.Equal(got, []string{"mutex PASS no violation of mutex found", "live PASS no violation of live found"}) {
		t.Fatalf("later Job's rows\n%s", strings.Join(got, "\n"))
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

// wholeRow is a row whose checks run whole: mutex, a hold sampled and checked by TLC, guard, a
// hold sampled alone, bounded, an Apalache hold with a bound of 5 minutes, and a fault of mutex in
// exhaustive that observes guard in simulate. Each command is answered as passing, after the time
// Capture gives a command that ran; started lists what each ran.
func wholeRow(t *testing.T, dir string, deadline time.Time, started *[]string) []report.Row {
	t.Helper()
	s, m := searchFixture(t)
	withFakeServers(t, s)
	bounded := apalacheProperty("bounded", "hold")
	bounded.Timeout = "5m"
	m.Properties = []manifest.Property{{Name: "mutex", Kind: "hold"}, {Name: "guard", Kind: "hold", Stage: "simulate"}, bounded}
	f := faultPatch(t, s, "planted", "model/model.qnt", "baseline", "fault")
	f.Violates, f.Stage, f.Checks = "mutex", "exhaustive", []manifest.Check{{Property: "guard", Stage: "simulate"}}
	m.Faults = []manifest.Fault{f}
	ck, err := OpenCheckpoints(dir, "fixture", "ci", "row", continuedCommit, 1, deadline)
	if err != nil {
		t.Fatal(err)
	}
	s.options.Checkpoints = ck
	s.Capture = func(ctx context.Context, c checker.Command) checker.Output {
		switch {
		case c.Args[0] == "git":
			return checker.Capture(ctx, c)
		case isTranspile(c):
			return transpiledFrom(t, c)
		case isVerify(c):
			*started = append(*started, "verify")
			return cleanRun.answer(t, c)
		case isTLC(c):
			*started = append(*started, tlcSourceOf(t, c)+" "+tlcCheckOf(t, c))
			if tlcSourceOf(t, c) == "fault" {
				return checker.Output{Text: tlcBad, Code: 12}
			}
			return checker.Output{Text: tlcOK}
		}
		*started = append(*started, sourceOf(t, c)+" "+strings.Join(c.Args[slices.Index(c.Args, "--main")+2:], " "))
		return checker.Output{Text: simOK, Elapsed: new(time.Second)}
	}
	s.runSearchForTest(t, *m, []string{"simulate", "exhaustive"})
	return s.results.Rows
}

// A check of any kind that ended in an earlier Job of the row, a simulation and an Apalache check
// as much as a TLC run, is read from the store in the next Job, with its verdict, and not run again.
func TestACheckOfAnyKindThatEndedIsReadInTheNextJob(t *testing.T) {
	store := t.TempDir()
	var first, second []string
	rows := rowLines(wholeRow(t, store, time.Time{}, &first))
	if len(first) == 0 || !slices.Contains(first, "verify") || !slices.Contains(first, "baseline --invariants mutex guard") {
		t.Fatalf("first Job ran %q", first)
	}
	if again := rowLines(wholeRow(t, store, time.Time{}, &second)); len(second) != 0 || !slices.Equal(again, rows) {
		t.Fatalf("second Job ran %q; rows\n%s\nwant\n%s", second, strings.Join(again, "\n"), strings.Join(rows, "\n"))
	}
}

// A check that is not a TLC run never starts in a Job whose own time has less left than its bound:
// it is left for the next Job, with no result naming the continuation, and so is the observation
// that stands on it; TLC runs meanwhile. The next Job runs what was left and reads what ended.
func TestACheckThatDoesNotFitWhatIsLeftOfTheJobWaitsForTheNextJob(t *testing.T) {
	store := t.TempDir()
	var first, second []string
	rows := wholeRow(t, store, time.Now().Add(wrapUp+2*time.Minute), &first)
	if !slices.Equal(first, []string{"baseline q_inv == mutex", "fault q_inv == mutex"}) {
		t.Fatalf("first Job ran %q, want its TLC runs alone", first)
	}
	tail := "; row row continues in its next Job, from its TLC checkpoints in " + store + " (job fixture --depth ci --row row --commit " + continuedCommit + ")"
	for _, row := range rows {
		left := row.Verdict.Status == verdict.NoResult && strings.HasSuffix(row.Verdict.Detail, tail)
		switch {
		case row.Stage == "simulate" || row.Property == "bounded":
			if !left || row.Fault == "" && !strings.HasPrefix(row.Verdict.Detail, "left for the next Job: its ") {
				t.Errorf("%s", row.Line())
			}
		case row.Verdict.Status != verdict.Pass:
			t.Errorf("%s", row.Line())
		}
	}
	rows = wholeRow(t, store, time.Time{}, &second)
	slices.Sort(second) // The simulate and exhaustive stages run side by side.
	if want := []string{"baseline --invariants mutex guard", "fault --invariant=guard", "verify"}; !slices.Equal(second, want) {
		t.Fatalf("second Job ran %q, want %q", second, want)
	}
	for _, row := range rows {
		if row.Verdict.Status == verdict.NoResult {
			t.Errorf("%s", row.Line())
		}
	}
}

// The Progress line immediately after a completed checkpoint belongs to that checkpoint, not
// the stale progress before it or a later progress report. These are the real TLC line formats.
func TestCheckpointRecordsItsPostCheckpointProgress(t *testing.T) {
	for _, tt := range []struct {
		name, before, after string
		want                uint64
	}{
		{"grid", "109,499", "2,640,387", 2640387},
		{"first checkpoint Job", "1,919,604", "2,093,943", 2093943},
		{"recovered checkpoint Job", "2,700,998", "2,953,226", 2953226},
		{"no following progress", "109,499", "", 109499},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := t.TempDir()
			runContinued(t, store, time.Time{}, func(_ context.Context, c checker.Command) checker.Output {
				if tlcCheckOf(t, c) == "q_inv == mutex" {
					return checker.Output{Text: tlcOK}
				}
				run := filepath.Join(argAfterFlag(c, "-metadir"), tlcRunDir)
				file(t, run, "queue.chkpt", "checkpoint")
				pause := func() func() { return func() {} }
				c.Watch("Progress(468) at 2026-12-06 01:09:53: 3,488,995 states generated (3,488,995 s/min), "+tt.before+" distinct states found (109,499 ds/min), 467 states left on queue.", pause)
				c.Watch("Checkpointing of run "+run+"/", pause)
				c.Watch("Checkpointing completed at (2026-12-06 01:10:53)", pause)
				if tt.after != "" {
					c.Watch("Progress(2298) at 2026-12-06 01:10:53: 84,418,871 states generated (80,929,876 s/min), "+tt.after+" distinct states found (2,530,888 ds/min), 2,297 states left on queue.", pause)
					c.Watch("Progress(3000) at 2026-12-06 01:11:53: 90,000,000 states generated (5,581,129 s/min), 3,000,000 distinct states found (359,613 ds/min), 2,999 states left on queue.", pause)
				}
				return checker.Output{Text: tlcOK, Elapsed: new(time.Second)}
			})
			records, _ := filepath.Glob(filepath.Join(store, "checks", "*", "checkpoint.json"))
			if len(records) != 1 {
				t.Fatalf("checkpoint records %q", records)
			}
			var state checkpointRecord
			if err := readJSON(records[0], &state); err != nil || state.States == nil || *state.States != tt.want {
				t.Fatalf("checkpoint states %v, want %d (%v)", state.States, tt.want, err)
			}
		})
	}
}

// A whole check must recheck its fit after waiting for the shared checker slots.
func TestAWholeCheckRechecksItsJobTimeAfterWaitingForSlots(t *testing.T) {
	for _, stage := range []string{"simulate", "exhaustive"} {
		t.Run(stage, func(t *testing.T) {
			s, m := searchFixture(t)
			withFakeServers(t, s)
			ck, err := OpenCheckpoints(t.TempDir(), "fixture", "ci", "row", continuedCommit, 1, time.Time{})
			if err != nil {
				t.Fatal(err)
			}
			s.options.Checkpoints, s.slots = ck, newSlots(1)
			b := m.Depths["ci"].Simulate
			p := manifest.Property{Name: "mutex", Kind: "hold"}
			if stage == "exhaustive" {
				b, p = m.Depths["ci"].Exhaustive, apalacheProperty("bounded", "hold")
			}
			q, err := s.newSearch(t.Context(), *m, stage, *b)
			if err != nil {
				t.Fatal(err)
			}
			tree, err := s.quintTree(t.Context(), *m, treeOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer s.removeTree(tree)
			release, _ := s.holdSlots(t.Context(), 1)
			called := false
			s.Capture = func(context.Context, checker.Command) checker.Output {
				called = true
				return checker.Output{Text: simOK, Elapsed: new(time.Second)}
			}
			finished := make(chan report.Row, 1)
			go func() { finished <- q.one(t.Context(), tree, p, "hold", manifest.Fault{}, false) }()
			for {
				s.slots.mu.Lock()
				waiting := s.slots.waiters.Len() != 0
				s.slots.mu.Unlock()
				if waiting {
					break
				}
				select {
				case row := <-finished:
					release()
					t.Fatalf("check did not wait: %s", row.Line())
				case <-t.Context().Done():
					release()
					t.Fatal("check never waited for its slots")
				default:
					runtime.Gosched()
				}
			}
			// The wait consumed the Job's time; no command or check server may start now.
			ck.Deadline = time.Now().Add(wrapUp + time.Second)
			release()
			row := <-finished
			if called || row.Verdict.Status != verdict.NoResult || !strings.HasPrefix(row.Verdict.Detail, "left for the next Job:") {
				t.Fatalf("checker started=%t; %s", called, row.Line())
			}
		})
	}
}

// A simulation interrupted after starting restarts whole, but only within the unused part of
// its one bound. Reaching that bound is final, not another continuation and never a pass.
func TestAWholeCheckSharesItsBoundAcrossJobs(t *testing.T) {
	s, m := searchFixture(t)
	ck, err := OpenCheckpoints(t.TempDir(), "fixture", "ci", "row", continuedCommit, 1, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	s.options.Checkpoints = ck
	q, err := s.newSearch(t.Context(), *m, "simulate", *m.Depths["ci"].Simulate)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := s.quintTree(t.Context(), *m, treeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.removeTree(tree)
	p := manifest.Property{Name: "mutex", Kind: "hold"}
	ctx, cancel := context.WithCancel(t.Context())
	s.Capture = func(context.Context, checker.Command) checker.Output {
		cancel()
		return checker.Output{Code: -1, Problem: checker.Interrupted, Elapsed: new(2 * time.Minute)}
	}
	if row := q.one(ctx, tree, p, "hold", manifest.Fault{}, false); row.Verdict.Status != verdict.NoResult {
		t.Fatalf("interrupted check: %s", row.Line())
	}
	s.Capture = func(_ context.Context, c checker.Command) checker.Output {
		if c.Timeout != 8*time.Minute {
			t.Errorf("second Job's bound %s, want 8m left of 10m", c.Timeout)
		}
		return checker.Output{Code: -1, Problem: checker.TimedOutAfter(c.Timeout), Timeout: c.Timeout, Elapsed: new(8 * time.Minute)}
	}
	row := q.one(t.Context(), tree, p, "hold", manifest.Fault{}, false)
	if row.Verdict.Status != verdict.NoResult || !strings.Contains(row.Verdict.Detail, "timed out after 600s") || row.Elapsed == nil || *row.Elapsed != 10*time.Minute {
		t.Fatalf("exhausted check: %s, elapsed %v", row.Line(), row.Elapsed)
	}
	s.Capture = func(context.Context, checker.Command) checker.Output {
		t.Error("ran a simulation that had exhausted its bound")
		return checker.Output{Text: simOK}
	}
	if again := q.one(t.Context(), tree, p, "hold", manifest.Fault{}, false); again.Verdict.Detail != row.Verdict.Detail {
		t.Fatalf("replayed check: %s, want %s", again.Line(), row.Line())
	}
}

func TestAWholeCheckReplaysItsCompleteOutputAndOnlyItsOwnText(t *testing.T) {
	s, m := searchFixture(t)
	q, err := s.newSearch(t.Context(), *m, "simulate", *m.Depths["ci"].Simulate)
	if err != nil {
		t.Fatal(err)
	}
	store, tree := t.TempDir(), t.TempDir()
	file(t, tree, "model.qnt", "original text")
	want := checker.Output{Text: "failed check", Stderr: "checker diagnostic", Code: 1,
		Elapsed: new(time.Second), CPU: new(2 * time.Second), Started: time.Unix(1796515200, 0).UTC()}
	calls := 0
	run := func(_ context.Context, _ time.Duration) (checker.Output, string, []byte) {
		calls++
		return want, "12345", []byte("bounded result")
	}
	job := func() {
		t.Helper()
		ck, err := OpenCheckpoints(store, "fixture", "ci", "row", continuedCommit, 1, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		out, seed, result := q.whole(t.Context(), ck, tree, "one check", time.Minute, run)
		if !reflect.DeepEqual(out, want) || seed != "12345" || string(result) != "bounded result" {
			t.Fatalf("output %+v, seed %q, result %q; want %+v", out, seed, result, want)
		}
	}
	job()
	job()
	if calls != 1 {
		t.Fatalf("finished failing check ran %d times, want once", calls)
	}
	file(t, tree, "model.qnt", "changed text")
	job()
	if calls != 2 {
		t.Fatalf("changed text ran %d times, want a fresh check", calls)
	}
}

func TestTLCCheckpointPatternsMatchRecordedOutput(t *testing.T) {
	for _, tt := range []struct {
		start, end, progress, recovery string
	}{
		{
			"Checkpointing of run /scratch/legion-models-3342994746/tla-1632766944/1_run/26-12-06-01-09-50.263",
			"Checkpointing completed at (2026-12-06 01:10:53)",
			"Progress(2298) at 2026-12-06 01:10:53: 84,418,871 states generated (80,929,876 s/min), 2,640,387 distinct states found (2,530,888 ds/min), 2,297 states left on queue.",
			"Recovery completed. 2640355 states examined. 2298 states on queue.",
		},
		{
			"Checkpointing of run /scratch/meta/26-12-05-23-27-18.475/",
			"Checkpointing completed at (2026-12-05 23:50:06)",
			"Progress(6) at 2026-12-05 23:50:06: 4,401,338 states generated (668,191 s/min), 2,953,226 distinct states found (252,228 ds/min), 2,920,929 states left on queue.",
			"Recovery completed. 2093899 states examined. 2070557 states on queue.",
		},
	} {
		if !tlcCheckpointStart.MatchString(tt.start) || !tlcCheckpointEnd.MatchString(tt.end) ||
			!tlcDistinct.MatchString(tt.progress) || !tlcRecovered.MatchString(tt.recovery) {
			t.Errorf("watcher did not recognize recorded TLC output: %+v", tt)
		}
	}
}
