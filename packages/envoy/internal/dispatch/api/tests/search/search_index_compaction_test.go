//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func oweJoins(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := testwait.Context(t)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	indexes := []string{"search_items_bm25", "search_items_bm25_comment"}
	for _, index := range indexes {
		exec(`alter index ` + index + ` set (compaction = 'manual')`)
	}
	for n := range 9 {
		exec(`insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
			values ('comment', $1, now(), 'comment', $1, $2, to_tsvector('english', $2))`, fmt.Sprintf("joined-%d", n), fmt.Sprintf("comment %d alpha beta gamma", n))
		for _, index := range indexes {
			exec(`select bm25_spill_index('` + index + `')`)
		}
	}
	for _, index := range indexes {
		exec(`alter index ` + index + ` reset (compaction)`)
	}
	if owing := owingSearchIndexes(t, database); !slices.Equal(owing, indexes) {
		t.Fatalf("after nine spills %v owe a join, want %v", owing, indexes)
	}
}

func owingSearchIndexes(t *testing.T, database *store.Store) (owing []string) {
	t.Helper()
	ctx := testwait.Context(t)
	levels, err := database.SearchIndexLevels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range levels {
		owes, err := database.SearchIndexOwesJoin(ctx, index.Index)
		if err != nil {
			t.Fatal(err)
		}
		if owes {
			owing = append(owing, index.Index)
		}
	}
	return owing
}

// One pass joins until no index owes a join, on each index that owes one. While another process
// holds the lease of the steps it joins nothing, and says nothing of it.
//
// Negative control: a pass that runs one step leaves the second index as it was.
func TestASearchIndexCompactionPassJoinsUntilNothingIsOwed(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	oweJoins(t, database)
	other, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(ctx)
	if took, err := duty.TryTransactionLease(ctx, other, "search-index-compaction"); err != nil || !took {
		t.Fatalf("take the lease as another process's step does: took %v, %v", took, err)
	}
	pass := api.NewSearchIndexCompactionForTest(clock.Real(), database)
	before := owingSearchIndexes(t, database)
	if !api.SearchIndexCompactionRunForTest(pass, ctx) {
		t.Error("the pass beside another process's step failed, want it to leave the joins to that step")
	}
	if owing := owingSearchIndexes(t, database); !slices.Equal(owing, before) {
		t.Fatalf("the pass beside another process's step left %v owing a join, want %v", owing, before)
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if !api.SearchIndexCompactionRunForTest(pass, ctx) {
		t.Error("the pass failed")
	}
	if owing := owingSearchIndexes(t, database); len(owing) != 0 {
		t.Errorf("after the pass %v still owe a join", owing)
	}
}

// After the down file of search_items_unwritten a pass has no note to read. It joins as before, ends
// well, and logs no error.
//
// Negative control: a pass that takes the missing table for a failure logs an ERROR line each time.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the pass.
func TestAPassJoinsOnADatabaseWithoutTheNotes(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	database := storetest.Open(t)
	oweJoins(t, database)
	if _, err := database.Pool.Exec(testwait.Context(t), `alter table search_items_unwritten rename to search_items_unwritten_away`); err != nil {
		t.Fatal(err)
	}
	if !api.SearchIndexCompactionRunForTest(api.NewSearchIndexCompactionForTest(clock.Real(), database), testwait.Context(t)) {
		t.Error("the pass failed")
	}
	if owing := owingSearchIndexes(t, database); len(owing) != 0 {
		t.Errorf("after the pass %v still owe a join", owing)
	}
	for _, record := range records.Records() {
		if record.Level >= slog.LevelWarn {
			t.Errorf("the pass logged %s %q, want nothing above INFO", record.Level, record.Message)
		}
	}
}

// A database that ranks without bm25 indexes has none to join, and none of the functions that a
// pass calls: there the job ends at its start.
//
// Negative control: a job that does not read the ranking polls and logs a failure for ever.
func TestTheSearchIndexCompactionEndsWhereNoBM25IndexRanks(t *testing.T) {
	t.Parallel()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(testwait.Context(t), `drop extension pg_textsearch cascade`); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the job on a database without pg_textsearch", func() {
		api.RunSearchIndexCompaction(ctx, &store.Store{Pool: database.Pool})
	})
}

type scriptedStep struct {
	index string
	took  time.Duration
	err   error
}

type scriptedCompactor struct {
	t        *testing.T
	owing    []string
	segments map[string]int32
	unread   map[string]error
	steps    []scriptedStep
	reads    int
	asked    []string
	stepped  []string

	unwritten        int
	savedInAStep     int
	moved            int64
	movedInAWriteOut int64
	writeOuts        int
	wroteAfter       []int
	writeOutErr      error
}

func (c *scriptedCompactor) SearchIndexLevels(context.Context) ([]store.SearchIndexLevels, error) {
	c.reads++
	var levels []store.SearchIndexLevels
	for _, index := range []string{"first", "second"} {
		levels = append(levels, store.SearchIndexLevels{Index: index, Levels: []int32{c.segments[index], 1}})
	}
	return levels, nil
}

func (c *scriptedCompactor) SearchIndexOwesJoin(_ context.Context, index string) (bool, error) {
	c.asked = append(c.asked, index)
	return slices.Contains(c.owing, index), c.unread[index]
}

func (c *scriptedCompactor) spill(index string) {
	if c.segments == nil {
		c.segments = map[string]int32{}
	}
	c.segments[index]++
}

func (c *scriptedCompactor) CompactSearchIndex(_ context.Context, index string) (store.SearchIndexStep, error) {
	c.t.Helper()
	if len(c.steps) == 0 || c.steps[0].index != index {
		c.t.Fatalf("after the steps on %v the pass steps on %s, want %+v", c.stepped, index, c.steps)
	}
	step := c.steps[0]
	c.steps = c.steps[1:]
	c.stepped = append(c.stepped, index)
	c.unwritten += c.savedInAStep
	if step.err == nil {
		c.owing = slices.DeleteFunc(slices.Clone(c.owing), func(owed string) bool { return owed == index })
	}
	return store.SearchIndexStep{Ran: step.err == nil, Took: step.took, LevelsBefore: []int32{8}, Levels: []int32{0, 1}}, step.err
}

func (c *scriptedCompactor) SearchItemsUnwritten(context.Context) (store.SearchItemsUnwritten, error) {
	return store.SearchItemsUnwritten{Rows: c.unwritten, Moved: c.moved}, nil
}

func (c *scriptedCompactor) WriteOutSearchIndexes(context.Context, store.SearchItemsUnwritten) error {
	c.writeOuts++
	c.wroteAfter = append(c.wroteAfter, len(c.stepped))
	c.moved += c.movedInAWriteOut
	if c.writeOutErr == nil {
		c.unwritten = 0
	}
	return c.writeOutErr
}

func (c *scriptedCompactor) expect(owing []string, steps ...scriptedStep) {
	c.owing, c.steps = owing, steps
	for _, index := range owing {
		c.spill(index)
	}
}

func (c *scriptedCompactor) requireDone(when string) {
	c.t.Helper()
	if len(c.steps) != 0 {
		c.t.Fatalf("%s the pass ended before the steps %+v", when, c.steps)
	}
}

func compactionLines(records *logtest.Recorder, message string) (lines []map[string]string) {
	for _, record := range records.Records() {
		if record.Message != message {
			continue
		}
		line := map[string]string{"level": record.Level.String()}
		record.Attrs(func(attr slog.Attr) bool {
			line[attr.Key] = attr.Value.String()
			return true
		})
		lines = append(lines, line)
	}
	return lines
}

// Two steps in a row that are cut off on one index make one ERROR line that names it and its time,
// and an hour in which the process leaves that index alone, and does not ask whether it has segments
// to join: it still has. The other index goes on. A step between two cuts that is not cut off starts
// the count again.
//
// Negative controls: a pass that never pauses an index steps on it again at once; a count that no
// step sets back pauses the first index at its second cut; a pass that asks before it looks at the
// pause asks the paused index.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the passes.
func TestTwoCutOffStepsInARowPauseTheirIndexAlone(t *testing.T) {
	ctx := t.Context()
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	compactor := &scriptedCompactor{t: t}
	pass := api.NewSearchIndexCompactionForTest(fake, compactor)
	cut := scriptedStep{"first", 4 * time.Minute, fmt.Errorf("%w: the limit", store.ErrSearchIndexStepCut)}
	first, second := scriptedStep{index: "first"}, scriptedStep{index: "second"}
	run := func(when string) {
		t.Helper()
		if !api.SearchIndexCompactionRunForTest(pass, ctx) {
			t.Fatalf("%s the pass failed", when)
		}
		compactor.requireDone(when)
	}

	compactor.expect([]string{"first"}, cut, first)
	run("with one cut and then a join")
	if paused := compactionLines(records, api.SearchIndexCompactionPausedLineForTest); len(paused) != 0 {
		t.Fatalf("after one cut the pass says %v", paused)
	}
	compactor.expect([]string{"first", "second"}, cut, second, cut)
	run("with two cuts in a row")
	if paused := compactionLines(records, api.SearchIndexCompactionPausedLineForTest); len(paused) != 1 || paused[0]["level"] != "ERROR" || paused[0]["index"] != "first" || paused[0]["took"] != "4m0s" {
		t.Fatalf("after two cuts in a row the pass says %v, want one ERROR line with the index and its time", paused)
	}
	fake.Advance(api.SearchIndexCompactionPauseForTest - time.Second)
	compactor.expect([]string{"first", "second"}, second)
	compactor.asked = nil
	run("inside the pause")
	if slices.Contains(compactor.asked, "first") {
		t.Errorf("inside the pause the pass asks %q, want no question of the paused index", compactor.asked)
	}
	fake.Advance(time.Second)
	compactor.expect([]string{"first"}, first)
	run("after the pause")

	if cuts := compactionLines(records, api.SearchIndexStepCutLineForTest); len(cuts) != 3 || cuts[0]["level"] != "WARN" || cuts[0]["cut"] != "true" || cuts[0]["levels_before"] != "[8]" || cuts[0]["levels"] != "[0 1]" {
		t.Errorf("the three cuts say %v, want a WARN line each with the levels before and after", cuts)
	}
}

// A pass leaves an index to a VACUUM without a word and without a failure, and the index after it
// still gets its step. After half an hour of that it says so once. An index that got a step, or owes
// none any more, starts that time anew.
//
// Negative controls: a pass that counts the VACUUM as a failure ends as failed; one that keeps what it
// noted of a VACUUM that is done says nothing of the next one.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the passes.
func TestAPassLeavesAnIndexToAVacuum(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Unix(0, 0))
	compactor := &scriptedCompactor{t: t}
	pass := api.NewSearchIndexCompactionForTest(fake, compactor)
	vacuum := scriptedStep{index: "first", err: store.ErrSearchIndexStepBesideVacuum}
	run := func(when string, lines int, owing []string, steps ...scriptedStep) {
		t.Helper()
		compactor.expect(owing, steps...)
		if !api.SearchIndexCompactionRunForTest(pass, t.Context()) {
			t.Fatalf("%s the pass failed", when)
		}
		compactor.requireDone(when)
		if told := compactionLines(records, api.SearchIndexVacuumLongLineForTest); len(told) != lines {
			t.Fatalf("%s the passes say %v, want %d such lines", when, told, lines)
		}
	}

	run("beside a VACUUM of the first index", 0, []string{"first", "second"}, vacuum, scriptedStep{index: "second"}, vacuum)
	fake.Advance(api.SearchIndexVacuumLongForTest - time.Second)
	run("shortly before half an hour", 0, []string{"first"}, vacuum)
	fake.Advance(time.Second)
	run("after half an hour", 1, []string{"first"}, vacuum)
	fake.Advance(time.Hour)
	run("an hour later", 1, []string{"first"}, vacuum)
	if told := compactionLines(records, api.SearchIndexVacuumLongLineForTest)[0]; told["level"] != "WARN" || told["index"] != "first" || told["for"] != "30m0s" {
		t.Errorf("the line of a long VACUUM is %v, want a WARN with the index and the time", told)
	}

	run("once the VACUUM is done", 1, []string{"first"}, scriptedStep{index: "first"})
	run("beside the next VACUUM", 1, []string{"first"}, vacuum)
	fake.Advance(api.SearchIndexVacuumLongForTest)
	run("half an hour later", 2, []string{"first"}, vacuum)
	run("with nothing owed after it", 2, nil)
	run("beside a third VACUUM", 2, []string{"first"}, vacuum)
	fake.Advance(api.SearchIndexVacuumLongForTest)
	run("half an hour into the third", 3, []string{"first"}, vacuum)
	if failed := compactionLines(records, api.SearchIndexStepFailedLineForTest); len(failed) != 0 {
		t.Errorf("the passes beside a VACUUM say %v, want no failure", failed)
	}
}

// A step of more than five seconds logs its line at INFO, and a shorter one at DEBUG, since steps
// are short and many. A step that gave up its wait for a lock is tried again at a later pass, and
// the index after it still gets its step.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the pass.
func TestASlowStepLogsItsLineAndABusyIndexHoldsUpNoOther(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	compactor := &scriptedCompactor{t: t}
	pass := api.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor)
	busy := scriptedStep{"first", 40 * time.Second, fmt.Errorf("%w: the lock", store.ErrSearchIndexStepBusy)}
	compactor.expect([]string{"first", "second"}, busy, scriptedStep{index: "second", took: 6 * time.Second}, scriptedStep{index: "first", took: time.Second})
	if !api.SearchIndexCompactionRunForTest(pass, t.Context()) {
		t.Fatal("the pass failed")
	}
	compactor.requireDone("over a busy index and a slow step")
	lines := compactionLines(records, api.SearchIndexStepLineForTest)
	if len(lines) != 2 || lines[0]["level"] != "INFO" || lines[0]["index"] != "second" || lines[0]["took"] != "6s" || lines[0]["cut"] != "false" ||
		lines[0]["levels_before"] != "[8]" || lines[0]["levels"] != "[0 1]" || lines[1]["level"] != "DEBUG" {
		t.Errorf("a step of 6 s and one of 1 s say %v, want an INFO line with its index, time and levels, and a DEBUG line", lines)
	}
	if waited := compactionLines(records, api.SearchIndexStepBusyLineForTest); len(waited) != 1 || waited[0]["index"] != "first" {
		t.Errorf("the step that gave up its wait says %v, want one line that names its index", waited)
	}
}

// An index whose question or step fails is logged and left for the rest of the pass, and the index
// after it is still joined. The pass answers that it failed, so the next one comes later, and tries
// the index again.
//
// Negative controls: a pass that ends at the first failure never joins the second index; one that
// goes on without leaving the failed index out tries it again once the second is joined; one that
// answers that it went well keeps no longer wait.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the passes.
func TestAnIndexThatFailsHoldsUpNoOtherAndIsTriedOnceAPass(t *testing.T) {
	broken := errors.New("the index is broken")
	for _, row := range []struct {
		name, line string
		unread     map[string]error
		steps      []scriptedStep
	}{
		{"its question fails", api.SearchIndexCompactionReadLineForTest, map[string]error{"first": broken}, []scriptedStep{{index: "second"}}},
		{"its step fails", api.SearchIndexStepFailedLineForTest, nil, []scriptedStep{{index: "first", err: broken}, {index: "second"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			compactor := &scriptedCompactor{t: t, unread: row.unread}
			pass := api.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor)
			for n := 1; n <= 2; n++ {
				compactor.expect([]string{"first", "second"}, row.steps...)
				if api.SearchIndexCompactionRunForTest(pass, t.Context()) {
					t.Errorf("pass %d answers that it went well, want that it failed", n)
				}
				compactor.requireDone(fmt.Sprintf("in pass %d", n))
				asked := 0
				for _, index := range compactor.asked {
					if index == "first" {
						asked++
					}
				}
				if lines := compactionLines(records, row.line); asked != n || len(lines) != n || lines[n-1]["level"] != "ERROR" || lines[n-1]["index"] != "first" || lines[n-1]["error"] != broken.Error() {
					t.Fatalf("after pass %d the failing index was asked %d times and the passes say %v, want one question and one ERROR line of it for each pass", n, asked, lines)
				}
			}
		})
	}
}

// After a no, an index is asked again only once its segment counts have changed, or ten minutes have
// passed since that no.
//
// Negative controls: a pass that remembers no answer asks both at each pass; one that does not
// compare the counts leaves the first index out when it has changed; one that lets no time pass
// never asks the second index again.
func TestASearchIndexIsAskedAgainOnlyOnceItsAnswerCanHaveChanged(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(0, 0))
	compactor := &scriptedCompactor{t: t}
	pass := api.NewSearchIndexCompactionForTest(fake, compactor)
	asks := func(when string, want ...string) {
		t.Helper()
		compactor.asked = nil
		if !api.SearchIndexCompactionRunForTest(pass, t.Context()) {
			t.Fatalf("%s the pass failed", when)
		}
		if !slices.Equal(compactor.asked, want) {
			t.Errorf("%s the pass asks %q, want %q", when, compactor.asked, want)
		}
	}
	asks("at its start", "first", "second")
	asks("with the same counts")
	fake.Advance(time.Minute)
	compactor.spill("first")
	asks("with one more segment in the first index", "first")
	asks("with the same counts again")
	fake.Advance(9*time.Minute - time.Second)
	asks("a second before the second index's no is ten minutes old")
	fake.Advance(time.Second)
	asks("ten minutes after the second index's no", "second")
	fake.Advance(time.Minute)
	asks("ten minutes after the first index's last no", "first")
}

// A pass writes the indexes out once enough notes can be cleared, or ten minutes after it first saw
// one. A write-out that finds the lease held is tried again at the next pass and is no failure; one
// that fails makes the pass a failed one.
//
// Negative control: a pass that counts the ten minutes from its last write-out writes out at once.
func TestAPassWritesTheIndexesOutAtEnoughNotesOrTenMinutesAfterTheFirst(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(0, 0))
	compactor := &scriptedCompactor{t: t}
	pass := api.NewSearchIndexCompactionForTest(fake, compactor)
	run := func(when string, writeOuts int, ok bool) {
		t.Helper()
		before := compactor.writeOuts
		if ran := api.SearchIndexCompactionRunForTest(pass, t.Context()); ran != ok {
			t.Errorf("%s the pass answers %t, want %t", when, ran, ok)
		}
		if wrote := compactor.writeOuts - before; wrote != writeOuts {
			t.Errorf("%s the pass writes out %d times, want %d", when, wrote, writeOuts)
		}
	}
	run("with no note", 0, true)
	fake.Advance(time.Hour)
	compactor.unwritten = 1
	run("with a first note", 0, true)
	fake.Advance(10*time.Minute - time.Second)
	run("a second before the ten minutes end", 0, true)
	fake.Advance(time.Second)
	run("ten minutes after the first note", 1, true)
	compactor.unwritten = store.SearchItemsUnwrittenDue - 1
	run("with one note too few", 0, true)
	compactor.unwritten = store.SearchItemsUnwrittenDue
	compactor.writeOutErr = store.ErrSearchIndexStepHeld
	run("with enough notes and the lease held", 1, true)
	compactor.writeOutErr = errors.New("the server went away")
	run("with a write-out that fails", 1, false)
	compactor.writeOutErr = nil
	run("with enough notes", 1, true)
	run("after the write-out", 0, true)
}

// A key fill leaves no note of the rows that it moves, and moves a sequence on. The next pass writes the
// indexes out at once, and so does the first pass of a process that starts after a fill. Where the
// sequence moves on during a write-out, or the write-out does not end well, the pass after it writes
// out again.
//
// Negative control: a pass that takes the sequence as it stands after the write-out misses the rows
// that moved meanwhile.
func TestAPassWritesTheIndexesOutWhereAKeyFillMovedRows(t *testing.T) {
	t.Parallel()
	compactor := &scriptedCompactor{t: t}
	pass := api.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor)
	run := func(when string, writeOuts int, ok bool) {
		t.Helper()
		before := compactor.writeOuts
		if ran := api.SearchIndexCompactionRunForTest(pass, t.Context()); ran != ok {
			t.Errorf("%s the pass answers %t, want %t", when, ran, ok)
		}
		if wrote := compactor.writeOuts - before; wrote != writeOuts {
			t.Errorf("%s the pass writes out %d times, want %d", when, wrote, writeOuts)
		}
	}
	run("before any key fill", 0, true)
	compactor.moved = 3
	run("after a key fill", 1, true)
	run("with nothing moved since", 0, true)
	compactor.moved++
	compactor.movedInAWriteOut = 1
	run("with rows that move during the write-out", 1, true)
	compactor.movedInAWriteOut = 0
	run("after rows moved during a write-out", 1, true)
	compactor.moved++
	compactor.writeOutErr = store.ErrSearchIndexStepHeld
	run("with the lease held", 1, true)
	compactor.writeOutErr = errors.New("the server went away")
	run("with a write-out that fails", 1, false)
	compactor.writeOutErr = nil
	run("after both", 1, true)
	run("at the end", 0, true)
}

// A pass takes three steps, the first of them cut off, and 100 rows are saved in each. The pass writes
// the indexes out between the second step and the third, where enough notes are due, and does not wait
// for the end of its joins. After a write-out that fails it tries no other until the next pass.
//
// Negative control: a pass that writes out before its joins alone leaves all 300 notes.
func TestAPassWritesTheIndexesOutBetweenTwoStepsOfItsJoins(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		err  error
		left int
	}{{"a write-out that ends well", nil, 100}, {"a write-out that fails", errors.New("the server went away"), 300}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			compactor := &scriptedCompactor{t: t, savedInAStep: store.SearchItemsUnwrittenDue / 2, writeOutErr: row.err}
			pass := api.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor)
			compactor.expect([]string{"first", "second"}, scriptedStep{index: "first", err: store.ErrSearchIndexStepCut}, scriptedStep{index: "second"}, scriptedStep{index: "first"})
			if ran := api.SearchIndexCompactionRunForTest(pass, t.Context()); ran != (row.err == nil) {
				t.Errorf("the pass answers %t with the write-out's error %v", ran, row.err)
			}
			compactor.requireDone("with notes that come in during the joins")
			if !slices.Equal(compactor.wroteAfter, []int{2}) || compactor.unwritten != row.left {
				t.Errorf("the pass writes out after %v steps and leaves %d notes, want once after two and %d", compactor.wroteAfter, compactor.unwritten, row.left)
			}
		})
	}
}

// Where another process's step runs, a pass asks no further than the first index that has segments to
// join: its step finds the lease held, and the pass ends well.
//
// Negative control: a pass that goes on after a held lease asks the second index too, and steps on
// it.
func TestAPassThatFindsTheLeaseHeldAsksNoFurther(t *testing.T) {
	t.Parallel()
	compactor := &scriptedCompactor{t: t}
	pass := api.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor)
	compactor.expect([]string{"first", "second"}, scriptedStep{index: "first", err: store.ErrSearchIndexStepHeld})
	if !api.SearchIndexCompactionRunForTest(pass, t.Context()) {
		t.Error("the pass beside another process's step failed, want it to leave the joins to that step")
	}
	compactor.requireDone("beside another process's step")
	if want := []string{"first"}; !slices.Equal(compactor.asked, want) {
		t.Errorf("beside another process's step the pass asks %q, want %q", compactor.asked, want)
	}
}

// Between two passes the job waits, on its clock, so an idle database is read once in each
// interval: the first pass reads that nothing is owed and arms the wait, and the second comes only
// when the clock gets there.
//
// Negative control: a job that waits for nothing reads on without a pause.
func TestTheSearchIndexCompactionWaitsBetweenItsPasses(t *testing.T) {
	t.Parallel()
	compactor := &scriptedCompactor{t: t}
	fake := clocktest.New(time.Unix(0, 0))
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		api.RunSearchIndexCompactionOnForTest(ctx, fake, compactor)
	}()
	first := fake.AwaitArmed(t, "the wait after the first pass", 1)[0]
	if ahead := first.Sub(fake.Now()); ahead < api.SearchIndexCompactionIntervalForTest || ahead > 2*api.SearchIndexCompactionIntervalForTest {
		t.Errorf("after its first pass the job waits %s, want about %s", ahead, api.SearchIndexCompactionIntervalForTest)
	}
	fake.Set(first)
	fake.AwaitArmedWhere(t, "the wait after the second pass", func(armed []time.Time) bool {
		return len(armed) == 1 && armed[0].After(first)
	})
	stop()
	testwait.Receive(t, "the job to end with its context", done)
	if compactor.reads != 2 {
		t.Errorf("two passes over an idle database read the indexes %d times, want 2", compactor.reads)
	}
}
