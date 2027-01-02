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

	"github.com/jackc/pgx/v5/pgxpool"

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

// A database that ranks without bm25 indexes has none to join or to write out, and none of the
// functions that a pass calls: there both jobs end at their start.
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
	testwait.Returns(t, "the jobs on a database without pg_textsearch", func() {
		upkeep := search.SearchIndexUpkeep{OneList: true, JoinsInSteps: true}
		search.RunSearchIndexCompaction(ctx, &store.Store{Pool: database.Pool}, upkeep)
		search.RunSearchIndexWriteOut(ctx, &store.Store{Pool: database.Pool}, upkeep)
	})
}

type scriptedStep struct {
	index string
	took  time.Duration
	err   error
}

type scriptedCompactor struct {
	scriptedWriter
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
	beforeLook int // what the process had asked of the database before its latest look
	ended      bool
	lookErr    error

	savedInAStep int
	wroteAfter   []int
	joinsLeft    int
	joinsErr     error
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
	c.beforeLook = c.reads + c.joinsLeft + c.scriptedWriter.reads
	return c.ended, c.lookErr
}

func (c *scriptedCompactor) WriteOutSearchIndexes(ctx context.Context, unwritten store.SearchItemsUnwritten, besideSteps bool) ([]string, error) {
	c.wroteAfter = append(c.wroteAfter, len(c.stepped))
	return c.scriptedWriter.WriteOutSearchIndexes(ctx, unwritten, besideSteps)
}

func (c *scriptedCompactor) LeaveSearchIndexJoinsToSteps(context.Context) error {
	c.joinsLeft++
	return c.joinsErr
}

func (c *scriptedCompactor) CompactFullSearchIndex(ctx context.Context, counted store.SearchIndexLevels, _ time.Duration) (store.SearchIndexStep, error) {
	return c.CompactSearchIndex(ctx, counted.Index)
}

func (c *scriptedCompactor) CompactLargeSegments(context.Context, store.SearchIndexLevels, int32) (store.SearchIndexStep, error) {
	c.t.Fatal("the pass joins large segments, which the script has none of")
	return store.SearchIndexStep{}, nil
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

// levelCompactor has one index with the segments of levels, and joins them as pg_textsearch does: eight of the
// lowest level that has as many become one of the next level. After a join into level 2 it has old pages to give
// back, which takes owed steps that are cut off. A short step that gives none back takes as long as joinTakes. One
// with its whole limit is cut off while cut is set.
type levelCompactor struct {
	scriptedCompactor
	levels    []int32
	owed      int
	joinTakes time.Duration
	cut       bool
	sync      bool
	limits    []time.Duration
}

func (c *levelCompactor) SearchIndexNames(context.Context) ([]string, error) {
	return []string{"first"}, nil
}

func (c *levelCompactor) SearchIndexLevels(_ context.Context, index string) (store.SearchIndexLevels, error) {
	return store.SearchIndexLevels{Index: index, Levels: slices.Clone(c.levels)}, nil
}

func (c *levelCompactor) SearchIndexOwesJoin(context.Context, string) (bool, error) {
	return true, nil
}

func (c *levelCompactor) CompactFullSearchIndex(_ context.Context, _ store.SearchIndexLevels, limit time.Duration) (store.SearchIndexStep, error) {
	c.t.Helper()
	if c.limits = append(c.limits, limit); len(c.limits) > 20 {
		c.t.Fatal("the pass takes one step after the other and does not end")
	}
	step := store.SearchIndexStep{NotShort: limit > 0 && c.sync}
	if limit > 0 && !c.sync {
		c.owed--
	}
	switch {
	case limit > 0 && !c.sync && (c.owed >= 0 || limit < c.joinTakes):
		return store.SearchIndexStep{}, store.ErrSearchIndexStepShort
	case limit == 0 && c.cut:
		return store.SearchIndexStep{}, fmt.Errorf("%w: the limit", store.ErrSearchIndexStepCut)
	}
	before := slices.Clone(c.levels)
	level := slices.IndexFunc(before, func(segments int32) bool { return segments >= 8 })
	c.levels[level] -= 8
	c.levels[level+1]++
	step.Ran, step.LevelsBefore, step.Levels = true, before, slices.Clone(c.levels)
	return step, nil
}

// passes answers what runs the next pass over the index and wants steps with limits of it.
func (c *levelCompactor) passes(t *testing.T) (run func(when string, limits ...time.Duration)) {
	fake := clocktest.New(time.Unix(0, 0))
	pass := search.NewSearchIndexCompactionInStepsForTest(fake, c)
	return func(when string, limits ...time.Duration) {
		t.Helper()
		c.limits = nil
		if !search.SearchIndexCompactionRunForTest(pass, t.Context()) || !slices.Equal(c.limits, limits) {
			t.Errorf("%s the pass takes steps with the limits %v, want %v", when, c.limits, limits)
		}
		fake.Advance(search.SearchIndexCompactionIntervalForTest)
	}
}

// Where only the steps join, a pass takes none while each level has fewer than eight segments, and one at eight.
//
// Negative control: a pass that asks the extension alone joins two segments.
func TestWhereOnlyTheStepsJoinAPassWaitsForAFullLevel(t *testing.T) {
	t.Parallel()
	compactor := &levelCompactor{scriptedCompactor: scriptedCompactor{t: t}, levels: []int32{7, 7, 0, 0, 0}}
	run := compactor.passes(t)
	run("with seven segments at two levels")
	compactor.levels[1] = 8
	run("with eight at the second one", 0)
	if want := []int32{7, 0, 1, 0, 0}; !slices.Equal(compactor.levels, want) {
		t.Errorf("the pass leaves the segments %v, want %v", compactor.levels, want)
	}
}

// largeCompactor is a levelCompactor whose steps also join segments of more than 512 MB, as pg_textsearch does: the
// four newest become one.
type largeCompactor struct {
	levelCompactor
	beside   int32
	joins    int
	largeErr error
}

func (c *largeCompactor) SearchIndexNames(context.Context) ([]string, error) {
	return []string{"first", "second"}, nil
}

func (c *largeCompactor) SearchIndexLevels(ctx context.Context, index string) (store.SearchIndexLevels, error) {
	if index == "second" {
		return store.SearchIndexLevels{Index: index, Levels: []int32{c.beside, 0, 0, 0, 0}}, nil
	}
	return c.levelCompactor.SearchIndexLevels(ctx, index)
}

func (c *largeCompactor) CompactLargeSegments(_ context.Context, _ store.SearchIndexLevels, stood int32) (store.SearchIndexStep, error) {
	c.t.Helper()
	before := slices.Clone(c.levels)
	if !store.SearchIndexLargeJoinDue(before, stood) {
		c.t.Errorf("the pass asks for a join of large segments at %v with %d after the last one", before, stood)
	}
	if c.joins++; c.joins > 20 {
		c.t.Fatal("the pass joins large segments one time after the other and does not end")
	}
	if c.largeErr != nil {
		return store.SearchIndexStep{LevelsBefore: before, Levels: before}, c.largeErr
	}
	c.levels[3] -= 3
	return store.SearchIndexStep{Ran: true, LevelsBefore: before, Levels: slices.Clone(c.levels)}, nil
}

// Where only the steps join, segments of more than 512 MB are joined once eight stand, four of them are new since the
// last such join, and no step has joined small segments of any index for five minutes, whichever process made it, or
// 32 stand. No lower level is full then, and no old pages wait. A join that is cut off is tried again only with four
// more, one that could not run or gave way is tried at the next pass, and a join that another process made counts as
// the last one. A worker that starts takes eight for due. Each run here joins eight small segments first where it has
// them, because only those end the wait for old pages, also in a worker that starts.
//
// Negative controls: a pass that goes by the number alone joins beside the joins of small segments; one that waits
// for quiet alone never joins under a load that does not rest; one that looks at its own index alone joins right
// after a step on another; one that joins at eight alone joins again at each new one; one that forgets a cut tries
// it again in the same pass; one that goes by its own joins alone waits for too many after another process's; one
// that passes over the old pages gives those of a large join back in one go.
func TestWhereOnlyTheStepsJoinLargeSegmentsWaitForQuiet(t *testing.T) {
	t.Parallel()
	const quiet = search.SearchIndexLargeJoinQuietForTest
	worker := func(large int32) (*largeCompactor, func(when string, small, large int32, rest time.Duration, joins int)) {
		c := &largeCompactor{levelCompactor: levelCompactor{scriptedCompactor: scriptedCompactor{t: t}, levels: []int32{0, 0, 0, large, 0}}}
		fake := clocktest.New(time.Unix(0, 0))
		pass := search.NewSearchIndexCompactionInStepsForTest(fake, c)
		return c, func(when string, small, large int32, rest time.Duration, joins int) {
			t.Helper()
			c.levels[0], c.levels[3], c.limits, c.joins = small, large, nil, 0
			for _, wait := range []time.Duration{0, rest} {
				fake.Advance(wait)
				if !search.SearchIndexCompactionRunForTest(pass, t.Context()) {
					t.Errorf("%s a pass fails", when)
				}
			}
			if c.joins != joins {
				t.Errorf("%s the passes make %d joins of large segments, want %d; they took steps with the limits %v", when, c.joins, joins, c.limits)
			}
			c.levels[1] = 0
		}
	}
	c, run := worker(8)
	c.beside = 7
	run("less than five minutes after a join of small ones", 8, 8, quiet-time.Second, 0)
	c.beside = 0
	run("less than five minutes after another process's step on another index", 0, 8, quiet-time.Second, 0)
	run("five minutes after that step", 0, 8, time.Second, 1)

	c, run = worker(7)
	run("with seven", 8, 7, quiet, 0)
	run("with eight in a worker that began with seven", 8, 8, quiet, 1)
	run("with three new ones after a join that left five", 8, 8, quiet, 0)
	run("with four new ones, less than five minutes after a join of small ones", 8, 9, quiet-time.Second, 0)
	run("with four new ones and quiet", 8, 9, quiet, 1)
	c.owed = 2
	run("while old pages wait", 8, 10, quiet, 0)
	run("as the last old pages are given back", 8, 10, quiet, 0)
	run("once the old pages are given back", 8, 10, quiet, 1)

	_, run = worker(31)
	run("with 31 and no quiet", 8, 31, 0, 0)
	run("with 32 and no quiet", 8, 32, 0, 1)

	c, run = worker(8)
	c.levels[1] = 7
	run("with eight, where a join below leaves old pages", 8, 8, quiet, 0)
	run("with those given back", 8, 8, quiet, 1)

	c, run = worker(12)
	c.largeErr = fmt.Errorf("%w: the limit", store.ErrSearchIndexStepCut)
	run("with a join that is cut off", 8, 12, quiet, 1)
	c.largeErr = nil
	run("with three more after the cut", 8, 15, quiet, 0)
	run("after another process's join left nine", 8, 9, quiet, 0)
	run("with four new ones after that", 8, 13, quiet, 1)

	c, run = worker(8)
	for _, err := range []error{store.ErrSearchIndexStepBusy, store.ErrSearchIndexStepGaveWay} {
		c.largeErr = err
		run(fmt.Sprintf("with a step that ends with %q", err), 8, 8, quiet, 1)
	}
	c.largeErr = nil
	run("once a step can end", 8, 8, quiet, 1)
}

// shortStep is the limit that a pass gives the nth short step after a large join: a second, and five seconds for
// every eighth of the first 32 and for every 32nd, which also has to join eight segments.
func shortStep(n int) time.Duration {
	if n%32 == 0 || n < 32 && n%8 == 0 {
		return 5 * time.Second
	}
	return time.Second
}

// After a step that made a large segment, where only the steps join, the next step has one second, and each
// later pass gives it another, until one ends by itself. Those cuts do not rest the index, and two cuts of a
// step with its whole limit do. Where the join of the step needs more than a second, a longer call ends it.
// Where the short steps do not end, a pass says so once and gives the next step its whole limit. It also says so
// once where the database refuses the short limit.
//
// Negative controls: a pass that gives each step its whole limit takes the one after the large join with it; one
// that counts the short cuts rests the index after two; one that never stops them takes a short step for ever;
// one whose calls all have a second takes them all, and warns, where the join needs 1.7 seconds.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the passes.
func TestThePagesOfALargeJoinAreGivenBackInShortSteps(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	lines := func(when string, want map[string]int) {
		t.Helper()
		for _, line := range []string{search.SearchIndexStepCutLineForTest, search.SearchIndexCompactionPausedLineForTest, search.SearchIndexGiveBackLongLineForTest} {
			if said := compactionLines(records, line); len(said) != want[line] {
				t.Errorf("%s the passes say %q %d times, want %d", when, line, len(said), want[line])
			}
		}
	}
	compactor := &levelCompactor{scriptedCompactor: scriptedCompactor{t: t}, levels: []int32{8, 7, 0, 0, 0}, owed: 3}
	run := compactor.passes(t)
	run("with eight small segments, whose join fills the next level", 0, 0)
	run("with old pages to give back and nothing to join")
	compactor.levels[0] = 8
	for n := range 3 {
		run(fmt.Sprintf("with eight small ones again, at call %d", n+1), time.Second)
	}
	run("once the old pages are given back", time.Second)
	lines("after three short steps that were cut off", nil)
	compactor.levels[0], compactor.cut = 8, true
	run("with the next eight, whose step is cut off twice by its own limit", 0, 0)
	run("in the hour after it")
	lines("after two cuts by the whole limit", map[string]int{search.SearchIndexStepCutLineForTest: 2, search.SearchIndexCompactionPausedLineForTest: 1})

	for _, large := range []struct {
		when   string
		levels []int32
		first  []time.Duration
	}{
		{"after a join that the pass made itself", []int32{0, 8, 0, 0, 0}, []time.Duration{0}},
		{"where larger segments stand at the first count", []int32{0, 0, 7, 0, 0}, nil},
	} {
		records = &logtest.Recorder{}
		logtest.SetDefault(t, records)
		compactor = &levelCompactor{scriptedCompactor: scriptedCompactor{t: t}, levels: slices.Clone(large.levels), owed: 3, joinTakes: 1700 * time.Millisecond}
		run = compactor.passes(t)
		run(large.when, large.first...)
		compactor.levels[0] = 8
		for n := 1; n <= 8; n++ {
			run(fmt.Sprintf("%s, with a join that needs 1.7 seconds, at call %d", large.when, n), shortStep(n))
		}
		if run(large.when + ", after the call that ended it"); compactor.levels[0] != 0 {
			t.Errorf("%s, after eight short steps the small segments are not joined: %v", large.when, compactor.levels)
		}
		lines(large.when+", after a join that needed the longer call", nil)

		compactor = &levelCompactor{scriptedCompactor: scriptedCompactor{t: t}, levels: slices.Clone(large.levels), owed: 1 << 20}
		run = compactor.passes(t)
		run(large.when, large.first...)
		compactor.levels[0] = 8
		for n := 1; n <= search.SearchIndexGiveBackCallsForTest; n++ {
			run(fmt.Sprintf("%s, with pages that do not end, at call %d", large.when, n), shortStep(n))
		}
		lines(large.when+", after the last short step", map[string]int{search.SearchIndexGiveBackLongLineForTest: 1})
		run(large.when+", after it", 0)
	}

	records = &logtest.Recorder{}
	logtest.SetDefault(t, records)
	compactor = &levelCompactor{scriptedCompactor: scriptedCompactor{t: t}, levels: []int32{8, 7, 0, 0, 0}, owed: 3, sync: true}
	run = compactor.passes(t)
	run("with eight small segments on a database that refuses the short limit", 0, 0)
	compactor.levels[0] = 8
	run("with the step after the large join there", time.Second)
	compactor.levels[0] = 8
	run("with the one after it", 0)
	if said := compactionLines(records, search.SearchIndexGiveBackSyncLineForTest); len(said) != 1 {
		t.Errorf("where the database refuses the short limit the passes say so %d times, want once", len(said))
	}
}

// recordedSteps is a store that takes no step: it notes the limit of each, and joined changes the segments instead.
type recordedSteps struct {
	*store.Store
	limits []time.Duration
	joined func(step int)
}

func (s *recordedSteps) SearchIndexOwesJoin(context.Context, string) (bool, error) {
	return true, nil
}

func (s *recordedSteps) CompactFullSearchIndex(_ context.Context, _ store.SearchIndexLevels, limit time.Duration) (store.SearchIndexStep, error) {
	s.limits = append(s.limits, limit)
	s.joined(len(s.limits))
	return store.SearchIndexStep{Ran: true}, nil
}

// The step after a join that made a segment of more than 64 MB gives the old pages back in a short step: after
// one of 64 to 512 MB, which eight smaller ones or eight of that size became, and after a larger one. A worker
// that starts after the join, as after a release, does so too. It is a new job on a store with connections of its
// own, and it shares nothing with the worker that made the join but the database. So what it knows of that join is
// what the index answers to its first count. While old pages can wait, a pass leaves eight larger segments alone
// until eight small ones stand, whose join a short step can end. A stand-in for bm25_level_counts keeps the
// segments of one index in a table, because a test cannot make segments of that size.
//
// Negative controls: a worker that goes by the joins it has seen itself gives its first step the whole limit; one
// that goes by segments of more than 512 MB gives it to the step after each smaller join; one that looks for a
// larger number of them gives it to the step after eight of 64 to 512 MB became one; one that steps at each full
// level tries a large join in a short step.
func TestAProcessStartedAfterALargeJoinGivesItsPagesBackInShortSteps(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`create schema stand_in`)
	exec(`create table stand_in.segments as select '{0,0,0,0,0}'::int[] as levels`)
	exec(`create function stand_in.bm25_level_counts(index regclass) returns int[] language plpgsql as $$
		begin
			return case when index = 'search_items_bm25'::regclass then (select levels from stand_in.segments) else '{0,0,0,0,0}' end;
		end $$`)
	type segments = []int32
	const whole, short = time.Duration(0), time.Second
	// run sets the first of levels, and each step of the pass the next one.
	worker := func() (run func(when string, levels []segments, limits ...time.Duration)) {
		fake := clocktest.New(time.Unix(0, 0))
		steps := &recordedSteps{Store: storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.ConnConfig.RuntimeParams["search_path"] = "stand_in, public"
		})}
		pass := search.NewSearchIndexCompactionInStepsForTest(fake, steps)
		return func(when string, levels []segments, limits ...time.Duration) {
			t.Helper()
			stand := func(step int) { exec(`update stand_in.segments set levels = $1`, levels[min(step, len(levels)-1)]) }
			stand(0)
			steps.limits, steps.joined = nil, stand
			if !search.SearchIndexCompactionRunForTest(pass, ctx) || !slices.Equal(steps.limits, limits) {
				t.Errorf("%s the pass takes steps with the limits %v, want %v", when, steps.limits, limits)
			}
			fake.Advance(search.SearchIndexCompactionIntervalForTest)
		}
	}
	first := worker()
	first("with eight small segments, then eight of up to 64 MB", []segments{{8, 7, 0, 0, 0}, {0, 8, 0, 0, 0}, {0, 0, 1, 0, 0}}, whole, whole)
	for _, join := range []struct {
		made          string
		before, after segments
	}{
		{"eight of 64 to 512 MB became one of that size", segments{0, 1, 8, 0, 0}, segments{0, 1, 1, 0, 0}},
		{"eight of 64 to 512 MB became one of more than 512 MB", segments{0, 1, 8, 0, 0}, segments{0, 1, 0, 1, 0}},
	} {
		first("with eight of 64 to 512 MB before the old pages are back", []segments{join.before, join.after})
		small := slices.Clone(join.before)
		small[0], small[1] = 8, 0
		first("with eight small ones as well", []segments{small, join.before, join.after}, short, whole)
		small = slices.Clone(join.after)
		small[0] = 8
		joined := slices.Clone(join.after)
		joined[1]++
		first("with eight small ones after "+join.made, []segments{small, joined}, short)
		first("with the next eight", []segments{small, joined}, whole)
		worker()("in a worker that starts after "+join.made, []segments{small, joined}, short)
	}
}

// besideAnotherWorker is a store whose question whether an index owes a join is slow: meanwhile happens before its
// answer.
type besideAnotherWorker struct {
	*store.Store
	meanwhile func()
}

func (s *besideAnotherWorker) SearchIndexOwesJoin(context.Context, string) (bool, error) {
	s.meanwhile()
	return true, nil
}

// Where another worker ends a large join after this one has counted the segments and before its step, the step
// would have its whole limit, for it knows nothing of that join. It joins nothing then, and the next pass gives the
// old pages back in a short step. A small segment that is written meanwhile keeps no step back. A join of segments of
// more than 512 MB stands aside in the same way, and comes once the old pages are back and five minutes were quiet.
// Stand-ins for bm25_level_counts and bm25_compact_step keep the segments of one index in a table, and the
// statement_timeout of each step.
//
// Negative controls: a step that asks under the lease only whether some level is full has 20 minutes after the other
// worker's join; one that wants the very counts of the pass waits for another pass at each new segment. A pass that
// takes the large join that stood aside for one that found nothing waits for four more segments.
func TestAWorkerGivesThePagesOfAnotherWorkersLargeJoinBackInShortSteps(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`create schema stand_in`)
	exec(`create table stand_in.segments as select '{0,0,0,0,0}'::int[] as levels`)
	exec(`create table stand_in.steps (seconds int)`)
	exec(`create function stand_in.bm25_level_counts(index regclass) returns int[] language plpgsql as $$
		begin
			return case when index = 'search_items_bm25'::regclass then (select levels from stand_in.segments) else '{0,0,0,0,0}' end;
		end $$`)
	exec(`create function stand_in.bm25_compact_step(regclass) returns boolean language plpgsql as $$
		begin
			insert into stand_in.steps select extract(epoch from current_setting('statement_timeout')::interval);
			if (select levels[1] >= 8 from stand_in.segments) then
				update stand_in.segments set levels[1] = levels[1] - 8, levels[2] = levels[2] + 1;
			else
				update stand_in.segments set levels[4] = levels[4] - 7;
			end if;
			return true;
		end $$`)
	type segments = []int32
	worker := &besideAnotherWorker{Store: storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "stand_in, public"
	})}
	fake := clocktest.New(time.Unix(0, 0))
	pass := search.NewSearchIndexCompactionInStepsForTest(fake, worker)
	const short, whole = int32(1), int32(20 * 60)
	const poll, quiet = search.SearchIndexCompactionIntervalForTest, search.SearchIndexLargeJoinQuietForTest
	for _, row := range []struct {
		when              string
		rest              time.Duration
		counted, standing segments
		want              []int32
	}{
		{"in its first pass", poll, segments{8, 1, 7, 0, 0}, nil, []int32{short}},
		{"where another worker joins eight of 64 to 512 MB meanwhile", poll, segments{8, 2, 7, 0, 0}, segments{8, 2, 0, 1, 0}, nil},
		{"in the next pass", poll, segments{8, 2, 0, 1, 0}, nil, []int32{short}},
		{"where a small segment is written meanwhile", poll, segments{8, 3, 0, 1, 0}, segments{9, 3, 0, 1, 0}, []int32{whole}},
		{"with eight of more than 512 MB and no quiet", poll, segments{8, 4, 0, 8, 0}, nil, []int32{short}},
		{"where another worker's join makes a ninth meanwhile", quiet, segments{0, 5, 0, 8, 0}, segments{0, 5, 0, 9, 0}, nil},
		{"with the old pages of that join", poll, segments{8, 5, 0, 9, 0}, nil, []int32{short}},
		{"five minutes after that", quiet, segments{0, 6, 0, 9, 0}, nil, []int32{whole}},
	} {
		fake.Advance(row.rest)
		exec(`truncate stand_in.steps`)
		exec(`update stand_in.segments set levels = $1`, row.counted)
		worker.meanwhile = func() {
			if row.standing != nil {
				exec(`update stand_in.segments set levels = $1`, row.standing)
			}
		}
		if !search.SearchIndexCompactionRunForTest(pass, ctx) {
			t.Errorf("%s the pass fails", row.when)
		}
		var took []int32
		if err := database.Pool.QueryRow(ctx, `select array_agg(seconds) from stand_in.steps`).Scan(&took); err != nil || !slices.Equal(took, row.want) {
			t.Errorf("%s the pass takes steps with a statement_timeout of %v s (%v), want %v", row.when, took, err, row.want)
		}
	}
}

// A pass leaves the joins to the steps before its own steps, each time, and writes nothing out. Where another
// session holds the lease of the steps, as a rebuild does, or a lock on an index, that is no failure.
// Without the setting a pass never asks for it.
//
// Negative controls: a job that asks once, at its start, leaves an index that is built later as it is built;
// one that asks whatever the setting says changes the indexes of a worker that is to behave as before.
func TestAPassLeavesTheJoinsToTheStepsWithNoWriteOutDue(t *testing.T) {
	t.Parallel()
	compactor := &scriptedCompactor{t: t, scriptedWriter: scriptedWriter{unwritten: store.SearchItemsUnwrittenKept}}
	pass := search.NewSearchIndexCompactionInStepsForTest(clocktest.New(time.Unix(0, 0)), compactor)
	for n, row := range []struct {
		err error
		ok  bool
	}{{nil, true}, {store.ErrSearchIndexStepHeld, true}, {store.ErrSearchIndexStepBusy, true}, {errors.New("the server went away"), false}, {nil, true}} {
		compactor.joinsErr = row.err
		if ok := search.SearchIndexCompactionRunForTest(pass, t.Context()); ok != row.ok || compactor.joinsLeft != n+1 {
			t.Errorf("pass %d, where leaving the joins to the steps answers %v, answers %t and has asked %d times, want %t and %[1]d", n+1, row.err, ok, compactor.joinsLeft, row.ok)
		}
	}
	if compactor.writeOuts != 0 {
		t.Errorf("the passes wrote the indexes out %d times, want that left to the other job", compactor.writeOuts)
	}
	without := &scriptedCompactor{t: t}
	if !search.SearchIndexCompactionRunForTest(search.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), without), t.Context()) || without.joinsLeft != 0 {
		t.Errorf("without the setting the pass leaves the joins to the steps %d times, want none", without.joinsLeft)
	}
}

// Where the joins are not left to the steps, a pass takes three steps, the first of them cut off, and 100
// rows are saved in each. The pass writes the indexes out after the first step, since a process writes out
// at its first note, and after the third, where enough notes are due again. After a write-out that fails it
// tries no other until the next pass.
//
// Negative control: a pass that writes out before its joins alone leaves all 300 notes.
func TestAPassWritesTheIndexesOutBetweenTwoStepsOfItsJoins(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		err   error
		after []int
		left  int
	}{{"a write-out that ends well", nil, []int{1, 3}, 0}, {"a write-out that fails", errors.New("the server went away"), []int{1}, 300}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			compactor := &scriptedCompactor{t: t, savedInAStep: store.SearchItemsUnwrittenDueBetweenSteps / 2, scriptedWriter: scriptedWriter{err: row.err}}
			pass := search.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor)
			compactor.expect([]string{"first", "second"}, scriptedStep{index: "first", err: store.ErrSearchIndexStepCut}, scriptedStep{index: "second"}, scriptedStep{index: "first"})
			if ran := search.SearchIndexCompactionRunForTest(pass, t.Context()); ran != (row.err == nil) {
				t.Errorf("the pass answers %t with the write-out's error %v", ran, row.err)
			}
			compactor.requireDone("with notes that come in during the joins")
			if !slices.Equal(compactor.wroteAfter, row.after) || compactor.besideSteps || compactor.unwritten != row.left {
				t.Errorf("the pass writes out after %v steps and leaves %d notes, beside the steps %t, want after %v and %d, between them", compactor.wroteAfter, compactor.unwritten, compactor.besideSteps, row.after, row.left)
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

// Each pass looks once, before all else, whether a session waits for another process's step: also where
// none owes a join, where the pass has paused them all and where they cannot be read, and where the joins
// are left to the steps. It says so where it ended a step or the look failed, and goes on.
//
// Negative controls: a pass that looks only where its own step finds the lease held, or only where it
// writes the indexes out itself, leaves the step of a process that is gone to its limit; one that looks at
// its end leaves it there for as long as the pass joins.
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
		for _, joinsInSteps := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, joins in steps %t", row.name, joinsInSteps), func(t *testing.T) {
				records := &logtest.Recorder{}
				logtest.SetDefault(t, records)
				compactor := &scriptedCompactor{t: t, ended: row.ended, lookErr: row.lookErr, unreadable: row.unreadable}
				pass := search.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor)
				if joinsInSteps {
					pass = search.NewSearchIndexCompactionInStepsForTest(clocktest.New(time.Unix(0, 0)), compactor)
				}
				if ok := search.SearchIndexCompactionRunForTest(pass, t.Context()); ok != (row.unreadable == nil) {
					t.Errorf("the pass answers %v, want %v", ok, row.unreadable == nil)
				}
				if compactor.looks != 1 || compactor.beforeLook != 0 || compactor.reads != 1 {
					t.Errorf("the pass looks %d times, after %d questions, and reads the indexes %d times, want one look before all else and one read", compactor.looks, compactor.beforeLook, compactor.reads)
				}
				for _, line := range []string{search.SearchIndexStepEndedLineForTest, search.SearchIndexStepLookLineForTest} {
					if got := len(compactionLines(records, line)); got != row.want[line] {
						t.Errorf("the pass writes %d lines %q, want %d", got, line, row.want[line])
					}
				}
			})
		}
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
		search.RunSearchIndexCompactionOnForTest(ctx, fake, compactor, search.SearchIndexUpkeep{OneList: true})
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
		search.RunSearchIndexCompactionOnForTest(ctx, fake, compactor, search.SearchIndexUpkeep{OneList: true})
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
