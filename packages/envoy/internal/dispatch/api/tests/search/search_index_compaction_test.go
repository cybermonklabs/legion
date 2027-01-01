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
	"github.com/sjawhar/envoy/internal/dispatch/api/search"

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
	indexes, err := database.SearchIndexNames(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range indexes {
		owes, err := database.SearchIndexOwesJoin(ctx, index)
		if err != nil {
			t.Fatal(err)
		}
		if owes {
			owing = append(owing, index)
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
	pass := search.NewSearchIndexCompactionForTest(clock.Real(), database)
	before := owingSearchIndexes(t, database)
	if !search.SearchIndexCompactionRunForTest(pass, ctx) {
		t.Error("the pass beside another process's step failed, want it to leave the joins to that step")
	}
	if owing := owingSearchIndexes(t, database); !slices.Equal(owing, before) {
		t.Fatalf("the pass beside another process's step left %v owing a join, want %v", owing, before)
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if !search.SearchIndexCompactionRunForTest(pass, ctx) {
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
	if !search.SearchIndexCompactionRunForTest(search.NewSearchIndexCompactionForTest(clock.Real(), database), testwait.Context(t)) {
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
		search.RunSearchIndexCompaction(ctx, &store.Store{Pool: database.Pool}, true)
	})
}

type scriptedStep struct {
	index string
	took  time.Duration
	err   error
}

type scriptedCompactor struct {
	t          *testing.T
	clock      *clocktest.Fake
	owing      []string
	segments   map[string]int32
	unreadable error
	uncounted  map[string]error
	unread     map[string]error
	steps      []scriptedStep
	reads      int
	asked      []string
	stepped    []string
	looks      int
	ended      bool
	lookErr    error

	unwritten        int
	savedInAStep     int
	moved            int64
	movedInAWriteOut int64
	writeOuts        int
	wroteAfter       []int
	writeOutErr      error
}

func (c *scriptedCompactor) SearchIndexNames(context.Context) ([]string, error) {
	c.reads++
	if c.unreadable != nil {
		return nil, c.unreadable
	}
	return []string{"first", "second"}, nil
}

func (c *scriptedCompactor) SearchIndexLevels(_ context.Context, index string) (store.SearchIndexLevels, error) {
	return store.SearchIndexLevels{Index: index, Levels: []int32{c.segments[index], 1}}, c.uncounted[index]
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
	if c.clock != nil {
		c.clock.Advance(step.took)
	}
	if step.err == nil && !slices.ContainsFunc(c.steps, func(later scriptedStep) bool { return later.index == index }) {
		c.owing = slices.DeleteFunc(slices.Clone(c.owing), func(owed string) bool { return owed == index })
	}
	return store.SearchIndexStep{Ran: step.err == nil, Took: step.took, LevelsBefore: []int32{8}, Levels: []int32{0, 1}}, step.err
}

func (c *scriptedCompactor) EndSearchIndexStepWaitedFor(context.Context) (bool, error) {
	c.looks++
	return c.ended, c.lookErr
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
	pass := search.NewSearchIndexCompactionForTest(fake, compactor)
	cut := scriptedStep{"first", 4 * time.Minute, fmt.Errorf("%w: the limit", store.ErrSearchIndexStepCut)}
	first, second := scriptedStep{index: "first"}, scriptedStep{index: "second"}
	run := func(when string) {
		t.Helper()
		if !search.SearchIndexCompactionRunForTest(pass, ctx) {
			t.Fatalf("%s the pass failed", when)
		}
		compactor.requireDone(when)
	}

	compactor.expect([]string{"first"}, cut, first)
	run("with one cut and then a join")
	if paused := compactionLines(records, search.SearchIndexCompactionPausedLineForTest); len(paused) != 0 {
		t.Fatalf("after one cut the pass says %v", paused)
	}
	compactor.expect([]string{"first", "second"}, cut, second, cut)
	run("with two cuts in a row")
	if paused := compactionLines(records, search.SearchIndexCompactionPausedLineForTest); len(paused) != 1 || paused[0]["level"] != "ERROR" || paused[0]["index"] != "first" || paused[0]["took"] != "4m0s" {
		t.Fatalf("after two cuts in a row the pass says %v, want one ERROR line with the index and its time", paused)
	}
	fake.Advance(search.SearchIndexCompactionPauseForTest - time.Second)
	compactor.expect([]string{"first", "second"}, second)
	compactor.asked = nil
	run("inside the pause")
	if slices.Contains(compactor.asked, "first") {
		t.Errorf("inside the pause the pass asks %q, want no question of the paused index", compactor.asked)
	}
	fake.Advance(time.Second)
	compactor.expect([]string{"first"}, first)
	run("after the pause")

	if cuts := compactionLines(records, search.SearchIndexStepCutLineForTest); len(cuts) != 3 || cuts[0]["level"] != "WARN" || cuts[0]["cut"] != "true" || cuts[0]["levels_before"] != "[8]" || cuts[0]["levels"] != "[0 1]" {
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
	pass := search.NewSearchIndexCompactionForTest(fake, compactor)
	vacuum := scriptedStep{index: "first", err: store.ErrSearchIndexStepBesideVacuum}
	run := func(when string, lines int, owing []string, steps ...scriptedStep) {
		t.Helper()
		compactor.expect(owing, steps...)
		if !search.SearchIndexCompactionRunForTest(pass, t.Context()) {
			t.Fatalf("%s the pass failed", when)
		}
		compactor.requireDone(when)
		if told := compactionLines(records, search.SearchIndexVacuumLongLineForTest); len(told) != lines {
			t.Fatalf("%s the passes say %v, want %d such lines", when, told, lines)
		}
	}

	run("beside a VACUUM of the first index", 0, []string{"first", "second"}, vacuum, scriptedStep{index: "second"}, vacuum)
	fake.Advance(search.SearchIndexVacuumLongForTest - time.Second)
	run("shortly before half an hour", 0, []string{"first"}, vacuum)
	fake.Advance(time.Second)
	run("after half an hour", 1, []string{"first"}, vacuum)
	fake.Advance(time.Hour)
	run("an hour later", 1, []string{"first"}, vacuum)
	if told := compactionLines(records, search.SearchIndexVacuumLongLineForTest)[0]; told["level"] != "WARN" || told["index"] != "first" || told["for"] != "30m0s" {
		t.Errorf("the line of a long VACUUM is %v, want a WARN with the index and the time", told)
	}

	run("once the VACUUM is done", 1, []string{"first"}, scriptedStep{index: "first"})
	run("beside the next VACUUM", 1, []string{"first"}, vacuum)
	fake.Advance(search.SearchIndexVacuumLongForTest)
	run("half an hour later", 2, []string{"first"}, vacuum)
	run("with nothing owed after it", 2, nil)
	run("beside a third VACUUM", 2, []string{"first"}, vacuum)
	fake.Advance(search.SearchIndexVacuumLongForTest)
	run("half an hour into the third", 3, []string{"first"}, vacuum)
	if failed := compactionLines(records, search.SearchIndexStepFailedLineForTest); len(failed) != 0 {
		t.Errorf("the passes beside a VACUUM say %v, want no failure", failed)
	}
}

// A step that was cancelled before its limit says one INFO line, and the index after it still gets
// its step. However often that comes in a row, it pauses no index, and between two cuts it does not
// start their count again.
//
// Negative controls: a pass that counts it as a cut pauses the first index at the second of them;
// one that lets it start the count again does not pause after the second cut.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the passes.
func TestAStepThatGaveWayIsNoCut(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	compactor := &scriptedCompactor{t: t}
	pass := search.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor)
	gave := scriptedStep{"first", 3 * time.Minute, fmt.Errorf("%w: the cancel", store.ErrSearchIndexStepGaveWay)}
	cut := scriptedStep{"first", 15 * time.Minute, fmt.Errorf("%w: the limit", store.ErrSearchIndexStepCut)}
	run := func(when string, owing []string, steps ...scriptedStep) {
		t.Helper()
		compactor.expect(owing, steps...)
		if !search.SearchIndexCompactionRunForTest(pass, t.Context()) {
			t.Fatalf("%s the pass failed", when)
		}
		compactor.requireDone(when)
	}

	run("with a join of the second index after the step that gave way", []string{"first", "second"}, gave, scriptedStep{index: "second"}, gave)
	run("with a third step that gave way", []string{"first"}, gave)
	if lines := compactionLines(records, search.SearchIndexStepGaveWayLineForTest); len(lines) != 3 || lines[0]["level"] != "INFO" || lines[0]["index"] != "first" || lines[0]["took"] != "3m0s" {
		t.Errorf("three steps that gave way say %v, want an INFO line each with the index and its time", lines)
	}
	if lines := compactionLines(records, search.SearchIndexStepCutLineForTest); len(lines) != 0 {
		t.Errorf("the steps that gave way say %v, want no line of a cut", lines)
	}
	run("with a cut before a step that gave way", []string{"first"}, cut, gave)
	if paused := compactionLines(records, search.SearchIndexCompactionPausedLineForTest); len(paused) != 0 {
		t.Fatalf("after one cut the pass says %v", paused)
	}
	run("with a second cut", []string{"first"}, cut)
	if paused := compactionLines(records, search.SearchIndexCompactionPausedLineForTest); len(paused) != 1 {
		t.Errorf("after the second cut the pass says %v, want one line of the pause", paused)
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
	pass := search.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor)
	busy := scriptedStep{"first", 40 * time.Second, fmt.Errorf("%w: the lock", store.ErrSearchIndexStepBusy)}
	compactor.expect([]string{"first", "second"}, busy, scriptedStep{index: "second", took: 6 * time.Second}, scriptedStep{index: "first", took: time.Second})
	if !search.SearchIndexCompactionRunForTest(pass, t.Context()) {
		t.Fatal("the pass failed")
	}
	compactor.requireDone("over a busy index and a slow step")
	lines := compactionLines(records, search.SearchIndexStepLineForTest)
	if len(lines) != 2 || lines[0]["level"] != "INFO" || lines[0]["index"] != "second" || lines[0]["took"] != "6s" || lines[0]["cut"] != "false" ||
		lines[0]["levels_before"] != "[8]" || lines[0]["levels"] != "[0 1]" || lines[1]["level"] != "DEBUG" {
		t.Errorf("a step of 6 s and one of 1 s say %v, want an INFO line with its index, time and levels, and a DEBUG line", lines)
	}
	if waited := compactionLines(records, search.SearchIndexStepBusyLineForTest); len(waited) != 1 || waited[0]["index"] != "first" {
		t.Errorf("the step that gave up its wait says %v, want one line that names its index", waited)
	}
}

// An index whose counts, question or step fails is logged and left alone for a minute, and the
// index after it is still joined. A pass that goes on for longer than that minute, because the other
// index still has segments to join, tries the failed one again, and so does a later pass.
//
// Negative controls: a pass that ends at the first failure never joins the second index; one that
// does not leave the failed index alone tries it again after each join of the second; one that
// leaves it out until the pass ends does not try it beside the second index's joins; one that sets
// no time leaves it out for good.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the passes.
func TestAnIndexThatFailsHoldsUpNoOtherAndIsTriedAgainAfterAMinute(t *testing.T) {
	broken := errors.New("the index is broken")
	first, second := scriptedStep{index: "first"}, scriptedStep{index: "second"}
	slow := scriptedStep{index: "second", took: 25 * time.Second}
	for _, row := range []struct {
		name, line        string
		uncounted, unread map[string]error
		try               []scriptedStep
	}{
		{name: "its counts cannot be read", line: search.SearchIndexCompactionReadLineForTest, uncounted: map[string]error{"first": broken}},
		{name: "its question fails", line: search.SearchIndexCompactionReadLineForTest, unread: map[string]error{"first": broken}},
		{name: "its step fails", line: search.SearchIndexStepFailedLineForTest, try: []scriptedStep{{index: "first", err: broken}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			fake := clocktest.New(time.Unix(0, 0))
			compactor := &scriptedCompactor{t: t, clock: fake, uncounted: row.uncounted, unread: row.unread}
			pass := search.NewSearchIndexCompactionForTest(fake, compactor)
			run := func(when string, want []string, steps ...scriptedStep) {
				t.Helper()
				before := len(records.Records())
				compactor.expect([]string{"first", "second"}, steps...)
				if !search.SearchIndexCompactionRunForTest(pass, t.Context()) {
					t.Errorf("%s the pass answers that it failed, want the failed index alone to wait", when)
				}
				var said []string
				for _, record := range records.Records()[before:] {
					record.Attrs(func(attr slog.Attr) bool {
						if attr.Key == "index" {
							said = append(said, record.Level.String()+" "+attr.Value.String())
						}
						return true
					})
				}
				if !slices.Equal(said, want) {
					t.Errorf("%s the pass says %q, want %q", when, said, want)
				}
				compactor.requireDone(when)
			}

			run("while the second index is joined for 75 seconds",
				[]string{"ERROR first", "INFO second", "INFO second", "INFO second", "ERROR first"},
				slices.Concat(row.try, []scriptedStep{slow, slow, slow}, row.try)...)
			fake.Advance(time.Minute - time.Second)
			run("a second before the failed index's minute is over", []string{"DEBUG second"}, second)
			fake.Advance(time.Second)
			compactor.uncounted, compactor.unread = nil, nil
			run("once the minute is over and the index is repaired", []string{"DEBUG first", "DEBUG second"}, first, second)

			for _, line := range compactionLines(records, row.line) {
				if line["error"] != broken.Error() || line["pause"] != "1m0s" {
					t.Errorf("a failure says %v, want its error and the minute for which the index is left alone", line)
				}
			}
			if lines := compactionLines(records, row.line); len(lines) != 2 {
				t.Errorf("two failures write %d lines %q, want 2", len(lines), row.line)
			}
		})
	}
}

// A pass that cannot read the indexes at all asks and joins nothing, and answers that it failed, so
// that the next one comes later.
//
// Negative control: a pass that answers that it went well keeps the job polling at its shortest
// interval while the database is away.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the pass.
func TestAPassThatCannotReadTheIndexesFails(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	compactor := &scriptedCompactor{t: t, unreadable: errors.New("the database is away")}
	compactor.expect([]string{"first", "second"})
	if search.SearchIndexCompactionRunForTest(search.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor), t.Context()) {
		t.Error("the pass answers that it went well, want that it failed")
	}
	if len(compactor.asked) != 0 {
		t.Errorf("the pass asks %q, want no question", compactor.asked)
	}
	if lines := compactionLines(records, search.SearchIndexCompactionReadLineForTest); len(lines) != 1 || lines[0]["level"] != "ERROR" || lines[0]["error"] != "the database is away" {
		t.Errorf("the pass says %v, want one ERROR line with the error", lines)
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
	pass := search.NewSearchIndexCompactionForTest(fake, compactor)
	asks := func(when string, want ...string) {
		t.Helper()
		compactor.asked = nil
		if !search.SearchIndexCompactionRunForTest(pass, t.Context()) {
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
	pass := search.NewSearchIndexCompactionForTest(fake, compactor)
	run := func(when string, writeOuts int, ok bool) {
		t.Helper()
		before := compactor.writeOuts
		if ran := search.SearchIndexCompactionRunForTest(pass, t.Context()); ran != ok {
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
	pass := search.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor)
	run := func(when string, writeOuts int, ok bool) {
		t.Helper()
		before := compactor.writeOuts
		if ran := search.SearchIndexCompactionRunForTest(pass, t.Context()); ran != ok {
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

// With the lists of each kind no search reads a note, so a pass writes out only to keep the notes few: at
// store.SearchItemsUnwrittenKept of them, and neither after ten minutes nor where the sequence has moved.
// A process that starts with the one list on what this left writes out at its first pass, where the
// sequence stands moved and where only the notes are many.
//
// Negative control: a pass of the one list in place of the first one writes out at its first run.
func TestAPassForTheListsOfKindsWritesOutOnlyToKeepTheNotesFew(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Unix(0, 0))
	compactor := &scriptedCompactor{t: t}
	run := func(pass func(context.Context) bool, when string, writeOuts int) {
		t.Helper()
		before := compactor.writeOuts
		if !pass(t.Context()) {
			t.Errorf("%s the pass failed", when)
		}
		if wrote := compactor.writeOuts - before; wrote != writeOuts {
			t.Errorf("%s the pass writes out %d times, want %d", when, wrote, writeOuts)
		}
	}
	kinds := search.NewSearchIndexCompactionOfKindsForTest(fake, compactor)
	ofKinds := func(ctx context.Context) bool { return search.SearchIndexCompactionRunForTest(kinds, ctx) }
	ofOneList := func(ctx context.Context) bool {
		return search.SearchIndexCompactionRunForTest(search.NewSearchIndexCompactionForTest(fake, compactor), ctx)
	}
	compactor.moved, compactor.unwritten = 1, store.SearchItemsUnwrittenKept-1
	run(ofKinds, "with one note too few and rows that moved", 0)
	fake.Advance(time.Hour)
	run(ofKinds, "an hour later", 0)
	compactor.unwritten = 1
	run(ofOneList, "with the one list, on a moved sequence,", 1)
	compactor.moved, compactor.unwritten = 0, store.SearchItemsUnwrittenKept-1
	run(ofOneList, "with the one list, on many notes,", 1)
	compactor.moved, compactor.unwritten = 1, store.SearchItemsUnwrittenKept
	run(ofKinds, "with enough notes", 1)
	run(ofKinds, "after that write-out", 0)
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
			pass := search.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor)
			compactor.expect([]string{"first", "second"}, scriptedStep{index: "first", err: store.ErrSearchIndexStepCut}, scriptedStep{index: "second"}, scriptedStep{index: "first"})
			if ran := search.SearchIndexCompactionRunForTest(pass, t.Context()); ran != (row.err == nil) {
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
	pass := search.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor)
	compactor.expect([]string{"first", "second"}, scriptedStep{index: "first", err: store.ErrSearchIndexStepHeld})
	if !search.SearchIndexCompactionRunForTest(pass, t.Context()) {
		t.Error("the pass beside another process's step failed, want it to leave the joins to that step")
	}
	compactor.requireDone("beside another process's step")
	if want := []string{"first"}; !slices.Equal(compactor.asked, want) {
		t.Errorf("beside another process's step the pass asks %q, want %q", compactor.asked, want)
	}
}

// Each pass looks once whether a session waits for another process's step, before it reads the
// indexes and whatever they owe: also where none owes a join, where the pass has paused them all and
// where they cannot be read. It says so where it ended a step or the look failed, and goes on.
//
// Negative control: a pass that looks only where its own step finds the lease held leaves the step of
// a process that is gone to its limit.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the passes.
func TestEachPassLooksAfterTheStepOfAnotherProcess(t *testing.T) {
	away := errors.New("the database is away")
	for _, row := range []struct {
		name       string
		ended      bool
		lookErr    error
		unreadable error
		want       map[string]int
	}{
		{name: "nobody waits for a step, and nothing is owed"},
		{name: "a session waits for a step", ended: true, want: map[string]int{search.SearchIndexStepEndedLineForTest: 1}},
		{name: "the look fails", lookErr: away, want: map[string]int{search.SearchIndexStepLookLineForTest: 1}},
		{name: "the indexes cannot be read", ended: true, unreadable: away, want: map[string]int{search.SearchIndexStepEndedLineForTest: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			compactor := &scriptedCompactor{t: t, ended: row.ended, lookErr: row.lookErr, unreadable: row.unreadable}
			pass := search.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor)
			if ok := search.SearchIndexCompactionRunForTest(pass, t.Context()); ok != (row.unreadable == nil) {
				t.Errorf("the pass answers %v, want %v", ok, row.unreadable == nil)
			}
			if compactor.looks != 1 || compactor.reads != 1 {
				t.Errorf("the pass looks %d times and reads the indexes %d times, want once each", compactor.looks, compactor.reads)
			}
			for _, line := range []string{search.SearchIndexStepEndedLineForTest, search.SearchIndexStepLookLineForTest} {
				if got := len(compactionLines(records, line)); got != row.want[line] {
					t.Errorf("the pass writes %d lines %q, want %d", got, line, row.want[line])
				}
			}
		})
	}
}

func TestASearchIndexCompactionThatKeepsFailingWaitsFiveSecondsDoubledUpToAMinute(t *testing.T) {
	t.Parallel()
	compactor := &scriptedCompactor{t: t, unreadable: errors.New("planted fault")}
	fake := clocktest.New(time.Unix(0, 0))
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		search.RunSearchIndexCompactionOnForTest(ctx, fake, compactor, true)
	}()
	jittered := false
	for i, want := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, time.Minute} {
		due := fake.AwaitArmed(t, fmt.Sprintf("the wait after failed pass %d", i+1), 1)[0]
		wait := due.Sub(fake.Now())
		if wait < want || wait >= want+want/10 {
			t.Errorf("after failed pass %d the job waits %v, want %v and a random part under a tenth of it", i+1, wait, want)
		}
		jittered = jittered || wait > want
		fake.Set(due)
	}
	if !jittered {
		t.Error("no wait after a failed pass has a random part")
	}
	stop()
	testwait.Receive(t, "the job to end with its context", done)
}

// An index whose segments cannot be counted is said and paused also where the pass ends before its
// turn, because another process's step holds the lease.
//
// Negative control: a pass that looks at an index's count only at its turn says nothing of it while
// the lease is held, and counts it again at each poll.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the passes.
func TestAnIndexThatCannotBeCountedIsSaidBesideAHeldLease(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	fake := clocktest.New(time.Unix(0, 0))
	compactor := &scriptedCompactor{t: t, uncounted: map[string]error{"second": errors.New("its first page is broken")}}
	pass := search.NewSearchIndexCompactionForTest(fake, compactor)
	run := func(when string, lines int) {
		t.Helper()
		compactor.expect([]string{"first"}, scriptedStep{index: "first", err: store.ErrSearchIndexStepHeld})
		if !search.SearchIndexCompactionRunForTest(pass, t.Context()) {
			t.Errorf("%s the pass failed, want it to leave the joins to the other process's step", when)
		}
		compactor.requireDone(when)
		said := compactionLines(records, search.SearchIndexCompactionReadLineForTest)
		if len(said) != lines {
			t.Fatalf("%s the passes say %v, want %d lines", when, said, lines)
		}
		for _, line := range said {
			if line["level"] != "ERROR" || line["index"] != "second" || line["pause"] != "1m0s" || line["error"] != "its first page is broken" {
				t.Errorf("%s a pass says %v, want an ERROR line with the index, its error and its pause", when, line)
			}
		}
	}
	run("beside a held lease", 1)
	fake.Advance(time.Minute - time.Second)
	run("a second before the pause is over", 1)
	fake.Advance(time.Second)
	run("once the pause is over", 2)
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
		search.RunSearchIndexCompactionOnForTest(ctx, fake, compactor, true)
	}()
	first := fake.AwaitArmed(t, "the wait after the first pass", 1)[0]
	if ahead := first.Sub(fake.Now()); ahead < search.SearchIndexCompactionIntervalForTest || ahead > 2*search.SearchIndexCompactionIntervalForTest {
		t.Errorf("after its first pass the job waits %s, want about %s", ahead, search.SearchIndexCompactionIntervalForTest)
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
