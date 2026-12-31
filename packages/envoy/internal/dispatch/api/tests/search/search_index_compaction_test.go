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
		search.RunSearchIndexCompaction(ctx, &store.Store{Pool: database.Pool})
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
	readErr  error
	asked    []string
	stepped  []string
	looks    int
	ended    bool
	lookErr  error
}

func (c *scriptedCompactor) SearchIndexLevels(context.Context) ([]store.SearchIndexLevels, error) {
	c.reads++
	if c.readErr != nil {
		return nil, c.readErr
	}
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
	if step.err == nil {
		c.owing = slices.DeleteFunc(slices.Clone(c.owing), func(owed string) bool { return owed == index })
	}
	return store.SearchIndexStep{Ran: step.err == nil, Took: step.took, LevelsBefore: []int32{8}, Levels: []int32{0, 1}}, step.err
}

func (c *scriptedCompactor) EndSearchIndexStepWaitedFor(context.Context) (bool, error) {
	c.looks++
	return c.ended, c.lookErr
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
	if lines := compactionLines(records, api.SearchIndexStepGaveWayLineForTest); len(lines) != 3 || lines[0]["level"] != "INFO" || lines[0]["index"] != "first" || lines[0]["took"] != "3m0s" {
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
		{"its question fails", search.SearchIndexCompactionReadLineForTest, map[string]error{"first": broken}, []scriptedStep{{index: "second"}}},
		{"its step fails", search.SearchIndexStepFailedLineForTest, nil, []scriptedStep{{index: "first", err: broken}, {index: "second"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			compactor := &scriptedCompactor{t: t, unread: row.unread}
			pass := search.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor)
			for n := 1; n <= 2; n++ {
				compactor.expect([]string{"first", "second"}, row.steps...)
				if search.SearchIndexCompactionRunForTest(pass, t.Context()) {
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
		{name: "a session waits for a step", ended: true, want: map[string]int{api.SearchIndexStepEndedLineForTest: 1}},
		{name: "the look fails", lookErr: away, want: map[string]int{api.SearchIndexStepLookLineForTest: 1}},
		{name: "the indexes cannot be read", ended: true, unreadable: away, want: map[string]int{api.SearchIndexStepEndedLineForTest: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			compactor := &scriptedCompactor{t: t, ended: row.ended, lookErr: row.lookErr, readErr: row.unreadable}
			pass := search.NewSearchIndexCompactionForTest(clocktest.New(time.Unix(0, 0)), compactor)
			if ok := search.SearchIndexCompactionRunForTest(pass, t.Context()); ok != (row.unreadable == nil) {
				t.Errorf("the pass answers %v, want %v", ok, row.unreadable == nil)
			}
			if compactor.looks != 1 || compactor.reads != 1 {
				t.Errorf("the pass looks %d times and reads the indexes %d times, want once each", compactor.looks, compactor.reads)
			}
			for _, line := range []string{api.SearchIndexStepEndedLineForTest, api.SearchIndexStepLookLineForTest} {
				if got := len(compactionLines(records, line)); got != row.want[line] {
					t.Errorf("the pass writes %d lines %q, want %d", got, line, row.want[line])
				}
			}
		})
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
		search.RunSearchIndexCompactionOnForTest(ctx, fake, compactor)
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
