package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fillLinks is how many rows of refs and of block_refs point at each issue of the fill's seed:
// ACME-3 and ACME-5 tie, which their keys break, and ACME-1 and ACME-4 have none.
var fillLinks = map[string][2]int{
	"ACME-1": {0, 0},
	"ACME-2": {1, 1},
	"ACME-3": {3, 0},
	"ACME-4": {0, 0},
	"ACME-5": {2, 1},
	"ACME-6": {1, 0},
}

// fillOrder is the order the fill counts the seed's issues in: the most links first, ties and the
// issues with none in key order.
var fillOrder = []string{"ACME-3", "ACME-5", "ACME-2", "ACME-6", "ACME-1", "ACME-4"}

// newFillSeed is a database of its own with the fill's seed committed: project ACME's issues of
// fillLinks, each with its rows of refs, from comments on ACME-1, and of block_refs, from blocks
// of a document of ACME.
func newFillSeed(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "ACME")
		for _, key := range slices.Sorted(maps.Keys(fillLinks)) {
			createFillIssue(t, tx, key)
		}
		document, _ := createReferenceArtifact(t, tx, "", "ACME", "fill")
		block := 0
		for _, key := range slices.Sorted(maps.Keys(fillLinks)) {
			for range fillLinks[key][0] {
				execFixture(t, tx, "cite "+key, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', $2, 'mentions')`,
					createReferenceComment(t, tx, "ACME-1"), key)
			}
			for range fillLinks[key][1] {
				block++
				execFixture(t, tx, "cite "+key+" from a block", `
					insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
					values ($1::uuid, $2, $3, 'issue', $4, 'mentions', 1)
				`, document, fmt.Sprintf("b%d", block), fmt.Sprintf("fill-block-%d", block), key)
			}
		}
	})
	return database
}

// createFillIssue makes issue key of ACME, its number its key's.
func createFillIssue(t *testing.T, tx pgx.Tx, key string) {
	t.Helper()
	var number int
	if _, err := fmt.Sscanf(key, "ACME-%d", &number); err != nil {
		t.Fatalf("number of %s: %v", key, err)
	}
	execFixture(t, tx, "create "+key, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'ACME', $2, 'Filled', '{"kind":"user","id":"alice"}', 'U')
	`, key, number)
}

// filledInOrder records each issue worker counts, in the order its counts commit.
type filledInOrder struct {
	mu     sync.Mutex
	issues []string
}

func (f *filledInOrder) record(issue string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issues = append(f.issues, issue)
}

func (f *filledInOrder) read() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.issues)
}

// recordFilled makes worker record each count it commits in order, and run at, where it is set, at
// every point.
func recordFilled(worker *BacklinkWorker, order *filledInOrder, at func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error) {
	worker.at = func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error {
		if point == backlinkCountAfterCommit {
			order.record(issue)
		}
		if at != nil {
			return at(ctx, point, tx, issue)
		}
		return nil
	}
}

// fillTimes is the definition's fill_started_at and fill_ended_at, zero where unset.
func fillTimes(t *testing.T, database *store.Store, definition string) (started, ended time.Time) {
	t.Helper()
	var start, end *time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		select fill_started_at, fill_ended_at from issue_backlink_count_definitions where id = $1
	`, definition).Scan(&start, &end); err != nil {
		t.Fatalf("read the fill of %s: %v", definition, err)
	}
	if start != nil {
		started = *start
	}
	if end != nil {
		ended = *end
	}
	return started, ended
}

// fillRound runs one round of worker's fill with one pass, the N of every check of the fill but
// those that set their own, failing t on an error.
func fillRound(t *testing.T, worker *BacklinkWorker) backlinkFillRound {
	t.Helper()
	round, err := worker.fill(context.Background(), 1)
	if err != nil {
		t.Fatalf("a round of the fill: %v", err)
	}
	return round
}

// TestFillOrder holds the fill's order and its end over the fill's seed, with no mark loop
// running but where a case runs it:
//
//   - most-links-first: the issues with rows pointing at them are counted first, the most first and
//     a tie in key order;
//   - zero-links-last: the issues with none come after them, in key order;
//   - new-issue-during-fill: an issue made with links once the fill has read its order is not in
//     that order and keeps the fill from ending; the mark loop counts it, by its own insert's mark,
//     and the next round ends the fill, after its count;
//   - issue-made-after-the-end: once the fill has ended, an issue made with links is counted by the
//     mark loop, and the fill's start and end stay as they were;
//   - n-passes-most-links-first: one process's round with N = 3 passes, held at the barrier, which
//     the check lets go one issue at a time (requireFillOrderAtTheBarrier): each pass that opens
//     holds the issue with the most links that is neither stored nor claimed;
//   - n-slots-two-processes: the same over two processes, each a child of this test binary
//     (TestTheBacklinkFillChild) with N = 3, so 6 passes for 3 slots. The second starts once the
//     first holds the 3 slots, and its passes look for a slot again for several back-offs with no
//     pass of the barrier moving; then each pass the check lets go stands past its commit until the
//     passes stand still again, so the slot its commit freed goes to a pass that had found none;
//   - stretch-ends-at-its-cap: over the fill's seed with ACME-7 and ACME-8 of 100,001 and 100,000
//     links and ACME-9 of at least backlinkFillAloneLinks links, which would take the running sum of
//     links one past backlinkFillAloneTotal, a round with N = 2 at the barrier counts ACME-7 and
//     then ACME-8 alone, each holding both slots (requireCountedAlone), and then ACME-9 and ACME-3
//     at once, one slot each: the stretch ends before the issue that would pass the cap;
//   - stretch-after-a-restart: over the same seed, a worker's round with one pass stops at its
//     count of ACME-8, after it stored ACME-7's, as a crash there would stop it; a new worker's
//     round with N = 2 counts ACME-8 alone, and then ACME-9 and ACME-3 at once, though the issues
//     left hold fewer links than backlinkFillAloneTotal: the stretch is the same over every issue,
//     stored or not.
//
// The cases before the last four run with one pass (fillRound), and compare the exact order of the
// counts' commits. Each ends with every stored count Q. The fill's rank and each of its count
// transactions hold max_parallel_workers_per_gather at 0, so the fill takes no parallel worker
// from the reads.
func TestFillOrder(t *testing.T) {
	t.Parallel()
	filled := func(t *testing.T) (*store.Store, *BacklinkWorker, []string) {
		t.Helper()
		database := newFillSeed(t)
		worker := newBacklinkWorker(t, database, "definition")
		order := &filledInOrder{}
		serial := map[backlinkPoint]int{}
		recordFilled(worker, order, func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error {
			if point != backlinkFillRanked && point != backlinkFillAfterSlot {
				return nil
			}
			var workers string
			if err := tx.QueryRow(ctx, `select pg_catalog.current_setting('max_parallel_workers_per_gather')`).Scan(&workers); err != nil {
				return fmt.Errorf("read the parallel workers of the fill at %s of %q: %w", point, issue, err)
			}
			if workers != "0" {
				return fmt.Errorf("the fill at %s of %q may plan %s parallel workers a gather, want 0", point, issue, workers)
			}
			serial[point]++
			return nil
		})
		if round := fillRound(t, worker); !round.ended || round.counted != len(fillLinks) {
			t.Fatalf("the fill's first round counted %d issues and ended %t, want every issue, %d, and its end", round.counted, round.ended, len(fillLinks))
		}
		if serial[backlinkFillRanked] == 0 || serial[backlinkFillAfterSlot] == 0 {
			t.Fatalf("the fill reached its rank %d times and its counts %d times with a serial plan, want both", serial[backlinkFillRanked], serial[backlinkFillAfterSlot])
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
		return database, worker, order.read()
	}
	t.Run("most-links-first", func(t *testing.T) {
		t.Parallel()
		_, _, order := filled(t)
		if len(order) < 4 || !slices.Equal(order[:4], fillOrder[:4]) {
			t.Errorf("the fill counted %q, want the issues with links first, the most first: %q", order, fillOrder[:4])
		}
	})
	t.Run("zero-links-last", func(t *testing.T) {
		t.Parallel()
		_, _, order := filled(t)
		if len(order) != len(fillOrder) || !slices.Equal(order[len(order)-2:], fillOrder[len(fillOrder)-2:]) {
			t.Errorf("the fill counted %q, want the issues with no link last, in key order: %q", order, fillOrder[len(fillOrder)-2:])
		}
	})
	t.Run("new-issue-during-fill", func(t *testing.T) {
		t.Parallel()
		database := newFillSeed(t)
		worker := newBacklinkWorker(t, database, "definition")
		order := &filledInOrder{}
		made := false
		recordFilled(worker, order, func(_ context.Context, point backlinkPoint, _ pgx.Tx, _ string) error {
			if point == backlinkFillRanked && !made {
				made = true
				commitBacklinkWrite(t, database, func(tx pgx.Tx) {
					createFillIssue(t, tx, "ACME-7")
					execFixture(t, tx, "cite ACME-7", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-7', 'mentions')`,
						createReferenceComment(t, tx, "ACME-1"))
				})
			}
			return nil
		})
		if round := fillRound(t, worker); round.ended {
			t.Error("the round during which ACME-7 was made ended the fill, with ACME-7 counted by nobody")
		}
		if !made {
			t.Fatal("the round never read its order")
		}
		if got := order.read(); !slices.Equal(got, fillOrder) {
			t.Errorf("the round counted %q, want the order it read before ACME-7 was made, %q", got, fillOrder)
		}
		if _, ended := fillTimes(t, database, worker.Definition); !ended.IsZero() {
			t.Errorf("the fill ended at %s with ACME-7 holding no stored count", ended)
		}
		worker.at = nil
		settleBacklinks(t, database, worker)
		if parts := storedBacklinkParts(t, database.Pool, "ACME-7", worker.Definition); len(parts) == 0 {
			t.Fatal("the mark loop stored no count of ACME-7, which its insert marked")
		}
		if round := fillRound(t, worker); !round.ended || round.counted != 0 {
			t.Errorf("the next round counted %d issues and ended %t, want none counted and the fill ended", round.counted, round.ended)
		}
		var counted, ended time.Time
		if err := database.Pool.QueryRow(context.Background(), `
			select c.first_counted_at, d.fill_ended_at from issue_backlink_counts c join issue_backlink_count_definitions d on d.id = c.definition_id
			where c.issue_key = 'ACME-7' and c.definition_id = $1 and c.part = ''
		`, worker.Definition).Scan(&counted, &ended); err != nil {
			t.Fatalf("read when ACME-7 was counted and the fill ended: %v", err)
		}
		if !ended.After(counted) {
			t.Errorf("the fill ended at %s, before ACME-7 was first counted at %s", ended, counted)
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
	t.Run("issue-made-after-the-end", func(t *testing.T) {
		t.Parallel()
		database, worker, _ := filled(t)
		worker.at = nil
		settleBacklinks(t, database, worker)
		started, ended := fillTimes(t, database, worker.Definition)
		if started.IsZero() || ended.IsZero() {
			t.Fatalf("the fill started at %s and ended at %s, want both recorded", started, ended)
		}
		commitBacklinkWrite(t, database, func(tx pgx.Tx) {
			createFillIssue(t, tx, "ACME-7")
			execFixture(t, tx, "cite ACME-7", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-7', 'mentions')`,
				createReferenceComment(t, tx, "ACME-1"))
		})
		settleBacklinks(t, database, worker)
		if round := fillRound(t, worker); !round.ended || round.counted != 0 {
			t.Errorf("a round after the end counted %d issues and ended %t, want nothing counted", round.counted, round.ended)
		}
		if afterStart, afterEnd := fillTimes(t, database, worker.Definition); !afterStart.Equal(started) || !afterEnd.Equal(ended) {
			t.Errorf("the fill's start and end moved from %s and %s to %s and %s", started, ended, afterStart, afterEnd)
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
	t.Run("n-passes-most-links-first", func(t *testing.T) {
		t.Parallel()
		database := newFillSeed(t)
		worker := newBacklinkWorker(t, database, "definition")
		barrier := holdBacklinkFillBarrier(t, database, backlinkFillBarrierKey, slices.Sorted(maps.Keys(fillLinks)))
		atBacklinkFillBarrier(worker, backlinkFillBarrierKey, 0)
		run := startFillRound(t, worker, 3, func() { barrier.releaseAll(t) })
		requireFillOrderAtTheBarrier(t, database, worker.Definition, barrier, nil, func() string {
			if run.over() {
				return fmt.Sprintf("the round ended (%v)", run.err)
			}
			return ""
		})
		if round := run.wait(t); !round.ended || round.counted != len(fillLinks) {
			t.Errorf("the round counted %d issues and ended %t, want every issue, %d, and its end", round.counted, round.ended, len(fillLinks))
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
	t.Run("n-slots-two-processes", func(t *testing.T) {
		t.Parallel()
		database := newFillSeed(t)
		worker := newBacklinkWorker(t, database, "definition")
		issues := slices.Sorted(maps.Keys(fillLinks))
		barrier := holdBacklinkFillBarrier(t, database, backlinkFillBarrierKey, issues)
		after := holdBacklinkFillBarrier(t, database, backlinkFillAfterKey, issues)
		t.Cleanup(func() {
			barrier.releaseAll(t)
			after.releaseAll(t)
		})
		child := backlinkFillChild{Database: database.Pool.Config().ConnString(), Definition: "definition", Passes: 3,
			Barrier: backlinkFillBarrierKey, After: backlinkFillAfterKey}
		child.Process = "backlink-fill-a"
		first := startBacklinkFillProcess(t, child)
		held := testwait.Until(t, "the first process's passes to hold the 3 slots at the barrier", func() ([]backlinkFillWait, bool) {
			ended := first.exited()
			waits := barrier.waiting(t, database.Pool)
			if len(waits) > 3 {
				t.Fatalf("%d passes of one process with 3 slots wait at the barrier: %v", len(waits), waits)
			}
			if len(waits) < 3 && ended {
				t.Fatalf("%s ended (%v) with %d passes at the barrier:\n%s", first.name, first.err, len(waits), first.output.String())
			}
			return waits, len(waits) == 3
		})
		child.Process = "backlink-fill-b"
		second := startBacklinkFillProcess(t, child)
		second.awaitRanked(t)
		testwait.Span(t, 4*backlinkFillBackOff,
			"a pass that finds no free slot takes nothing and writes nothing a check could wait for: the span lets the second process's passes look for a slot again several times")
		if waits := barrier.waiting(t, database.Pool); !slices.Equal(waits, held) || second.exited() {
			t.Fatalf("with the 3 slots held, the passes at the barrier moved from %v to %v (the second process ended: %t)", held, waits, second.exited())
		}
		processes := []*backlinkFillProcess{first, second}
		requireFillOrderAtTheBarrier(t, database, worker.Definition, barrier, after, func() string {
			for _, process := range processes {
				if process.exited() {
					return fmt.Sprintf("%s ended (%v):\n%s", process.name, process.err, process.output.String())
				}
			}
			return ""
		})
		for _, process := range processes {
			if roundErr := process.requireEnded(t); roundErr != "<nil>" {
				t.Errorf("%s's round ended with %s", process.name, roundErr)
			}
		}
		if _, ended := fillTimes(t, database, worker.Definition); ended.IsZero() {
			t.Error("the two processes' rounds counted every issue and neither ended the fill")
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
	// stretchSeed is the seed of the two cases of the stretch: the fill's seed with ACME-7 and
	// ACME-8, whose 200,001 links the fill counts alone, and ACME-9, which takes the running sum one
	// past backlinkFillAloneTotal.
	stretchSeed := func(t *testing.T) (*store.Store, []string) {
		t.Helper()
		large := map[string]int{"ACME-7": 100_001, "ACME-8": 100_000, "ACME-9": backlinkFillAloneTotal - 200_001 + 1}
		if large["ACME-9"] < backlinkFillAloneLinks {
			t.Fatalf("ACME-9 has %d links, fewer than backlinkFillAloneLinks: the case would not hold the stretch to its cap", large["ACME-9"])
		}
		return newLargeFillSeed(t, large), append(slices.Sorted(maps.Keys(fillLinks)), slices.Sorted(maps.Keys(large))...)
	}
	t.Run("stretch-ends-at-its-cap", func(t *testing.T) {
		t.Parallel()
		const passes = 2
		database, issues := stretchSeed(t)
		worker := newBacklinkWorker(t, database, "definition")
		barrier := holdBacklinkFillBarrier(t, database, backlinkFillBarrierKey, issues)
		atBacklinkFillBarrier(worker, backlinkFillBarrierKey, 0)
		run := startFillRound(t, worker, passes, func() { barrier.releaseAll(t) })
		stopped := func() string {
			if run.over() {
				return fmt.Sprintf("the round ended (%v)", run.err)
			}
			return ""
		}
		for _, issue := range []string{"ACME-7", "ACME-8"} {
			requireCountedAlone(t, database, worker.Definition, barrier, issue, passes, stopped)
			barrier.release(t, issue)
		}
		requireCountedTogether(t, database, worker.Definition, barrier, []string{"ACME-3", "ACME-9"}, passes, stopped)
		barrier.releaseAll(t)
		if round := run.wait(t); !round.ended || round.counted != len(issues) {
			t.Errorf("the round counted %d issues and ended %t, want every issue, %d, and its end", round.counted, round.ended, len(issues))
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
	t.Run("stretch-after-a-restart", func(t *testing.T) {
		t.Parallel()
		const passes = 2
		database, issues := stretchSeed(t)
		first := newBacklinkWorker(t, database, "definition")
		order := &filledInOrder{}
		recordFilled(first, order, func(_ context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
			if point == backlinkFillAfterSlot && issue == "ACME-8" {
				return errBacklinkStopped
			}
			return nil
		})
		if _, err := first.fill(context.Background(), 1); !errors.Is(err, errBacklinkStopped) {
			t.Fatalf("the fill stopped at its count of ACME-8 answered %v, want the fault that stopped it", err)
		}
		if got := order.read(); !slices.Equal(got, []string{"ACME-7"}) {
			t.Fatalf("the stopped fill committed the counts of %q, want ACME-7's alone", got)
		}
		next := &BacklinkWorker{Pool: database.Pool, Definition: first.Definition, Process: "backlink-test-next", Logger: first.Logger, build: first.build}
		barrier := holdBacklinkFillBarrier(t, database, backlinkFillBarrierKey, issues)
		atBacklinkFillBarrier(next, backlinkFillBarrierKey, 0)
		run := startFillRound(t, next, passes, func() { barrier.releaseAll(t) })
		stopped := func() string {
			if run.over() {
				return fmt.Sprintf("the round ended (%v)", run.err)
			}
			return ""
		}
		requireCountedAlone(t, database, next.Definition, barrier, "ACME-8", passes, stopped)
		barrier.release(t, "ACME-8")
		requireCountedTogether(t, database, next.Definition, barrier, []string{"ACME-3", "ACME-9"}, passes, stopped)
		barrier.releaseAll(t)
		if round := run.wait(t); !round.ended || round.counted != len(issues)-1 {
			t.Errorf("the new worker's round counted %d issues and ended %t, want every issue but ACME-7, %d, and the fill's end", round.counted, round.ended, len(issues)-1)
		}
		requireBacklinkCountsAreQ(t, database, next.Definition, backlinkReaders)
	})
}

// TestFillResumesAfterACrash holds the fill across a stop: a worker's fill is stopped by a fault in
// its third count, before that count's commit, as a crash there would stop it; a new worker of the
// same definition counts the issues the first did not store and no other, keeps the fill's start
// as the first round recorded it, and ends the fill, with every stored count Q.
func TestFillResumesAfterACrash(t *testing.T) {
	t.Parallel()
	database := newFillSeed(t)
	first := newBacklinkWorker(t, database, "definition")
	firstOrder := &filledInOrder{}
	counts := 0
	recordFilled(first, firstOrder, func(_ context.Context, point backlinkPoint, _ pgx.Tx, _ string) error {
		if point == backlinkCountAfterCount {
			if counts++; counts == 3 {
				return errBacklinkStopped
			}
		}
		return nil
	})
	if _, err := first.fill(context.Background(), 1); err == nil {
		t.Fatal("the stopped fill answered no error")
	}
	if got := firstOrder.read(); !slices.Equal(got, fillOrder[:2]) {
		t.Fatalf("the stopped fill committed the counts of %q, want the first two of its order, %q", got, fillOrder[:2])
	}
	started, ended := fillTimes(t, database, first.Definition)
	if started.IsZero() || !ended.IsZero() {
		t.Fatalf("after the stop the fill started at %s and ended at %s, want it started and not ended", started, ended)
	}

	next := &BacklinkWorker{Pool: database.Pool, Definition: first.Definition, Process: "backlink-test-next", Logger: first.Logger, build: first.build}
	nextOrder := &filledInOrder{}
	recordFilled(next, nextOrder, nil)
	if round := fillRound(t, next); !round.ended {
		t.Error("the new worker's round did not end the fill")
	}
	if got := nextOrder.read(); !slices.Equal(got, fillOrder[2:]) {
		t.Errorf("the new worker counted %q, want the issues the stopped fill did not store, in its order: %q", got, fillOrder[2:])
	}
	if afterStart, afterEnd := fillTimes(t, database, first.Definition); !afterStart.Equal(started) || afterEnd.IsZero() {
		t.Errorf("after the new worker's round the fill started at %s and ended at %s, want its start %s kept and an end", afterStart, afterEnd, started)
	}
	requireBacklinkCountsAreQ(t, database, first.Definition, backlinkReaders)
}

// TestTheFillMakesItsClaimRowsAsItsPassesReachThem holds a round's claim rows to the chunks of its
// order its passes have reached (backlinkFillClaimChunk), over the fill's seed with ACME-7 to
// ACME-518 of no link:
//
//   - at the first count of a round with one pass, after its slot and before its claim, the issues
//     with claim rows are the first chunk of the round's order: a prefix of it, and not all of it;
//   - that round is stopped at its count of the 101st issue of its order, as a crash there would
//     stop it, and a new worker's round with N = 3 ranks the issues it did not store, more than one
//     chunk of them, and counts every one of them, each pass's claim finding its issue's row, made
//     before the pass's snapshot, and ends the fill; every issue then has its claim row.
//
// The stopped round has one pass, as the other checks of a stop have: the stop of a round of
// several cancels its other passes mid-statement, and a claim one of them holds stays held until
// the server sees its connection go, which a round right after would skip.
func TestTheFillMakesItsClaimRowsAsItsPassesReachThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const passes = 3
	database := newFillSeed(t)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "create ACME-7 to ACME-518", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'ACME-' || n, 'ACME', n, 'Filled', '{"kind":"user","id":"alice"}', 'U' from pg_catalog.generate_series(7, 518) n
		`)
	})
	claimRows := func(ctx context.Context) ([]string, error) {
		rows, err := database.Pool.Query(ctx, `select issue_key from issue_backlink_count_claims`)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	}
	first := newBacklinkWorker(t, database, "definition")
	order := fillUnstored(t, database.Pool, first.Definition)
	if len(order) != 518 {
		t.Fatalf("the round ranks %d issues, want the seed's 518", len(order))
	}
	stop := order[100]
	var firstCount sync.Once
	var claimed []string
	var claimedErr error
	firstOrder := &filledInOrder{}
	recordFilled(first, firstOrder, func(ctx context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
		if point != backlinkFillAfterSlot {
			return nil
		}
		firstCount.Do(func() { claimed, claimedErr = claimRows(ctx) })
		if claimedErr != nil {
			return fmt.Errorf("read the claim rows at the round's first count: %w", claimedErr)
		}
		if issue == stop {
			return errBacklinkStopped
		}
		return nil
	})
	if _, err := first.fill(ctx, 1); !errors.Is(err, errBacklinkStopped) {
		t.Fatalf("the round stopped at its count of %s answered %v, want the fault that stopped it", stop, err)
	}
	chunk := len(claimed)
	if chunk == 0 || chunk == len(order) {
		t.Fatalf("at the round's first count %d of its %d issues had claim rows, want the first chunk of its order alone", chunk, len(order))
	}
	if want := order[:chunk]; !slices.Equal(slices.Sorted(slices.Values(claimed)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("at the round's first count the issues with claim rows were %q, want the first %d of its order, %q", claimed, chunk, want)
	}
	counted := firstOrder.read()
	left := len(order) - len(counted)
	if left <= chunk {
		t.Fatalf("the stopped round left %d issues unstored, want more than one chunk of %d for the next round: the seed is too small for the chunk", left, chunk)
	}

	next := &BacklinkWorker{Pool: database.Pool, Definition: first.Definition, Process: "backlink-test-next", Logger: first.Logger, build: first.build}
	nextOrder := &filledInOrder{}
	recordFilled(next, nextOrder, nil)
	round, err := next.fill(ctx, passes)
	if err != nil {
		t.Fatalf("the new worker's round: %v", err)
	}
	if !round.ended || round.counted != left {
		t.Errorf("the new worker's round counted %d issues and ended %t, want every issue the stopped round did not store, %d, and the fill's end", round.counted, round.ended, left)
	}
	if both := append(counted, nextOrder.read()...); !slices.Equal(slices.Sorted(slices.Values(both)), slices.Sorted(slices.Values(order))) {
		t.Errorf("the two rounds counted %d issues, want each of the %d issues once", len(both), len(order))
	}
	rows, err := claimRows(ctx)
	if err != nil {
		t.Fatalf("read the claim rows after the fill: %v", err)
	}
	if !slices.Equal(slices.Sorted(slices.Values(rows)), slices.Sorted(slices.Values(order))) {
		t.Errorf("after the fill %d issues have claim rows, want each of the %d issues", len(rows), len(order))
	}
}

// TestTheFillsRankCountsEachLinkTableThroughItsIndexOfTargets holds the plan of the fill's rank
// (backlinkFillRankSQL), explained in fillRank's own transaction at backlinkFillRanked, so under
// the settings fillRank takes, over the fill's seed with ACME-7 to ACME-1006 and about 24,000 rows
// of refs and as many of block_refs pointing at them, to what the rank's form guarantees: each
// link table is read through its index of targets (refs_to, block_refs_to_source), no hashed
// aggregate has a scan of a link table under it, and no sort takes the link rows before they are
// counted. It holds no node type or parent the planner may choose between, such as an index scan
// or an index-only scan, or the join that adds the two tables' counts.
func TestTheFillsRankCountsEachLinkTableThroughItsIndexOfTargets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := newFillSeed(t)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		document, _ := createReferenceArtifact(t, tx, "", "ACME", "rank")
		execFixture(t, tx, "create ACME-7 to ACME-1006", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'ACME-' || n, 'ACME', n, 'Filled', '{"kind":"user","id":"alice"}', 'U' from pg_catalog.generate_series(7, 1006) n
		`)
		execFixture(t, tx, "cite them from comments", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind)
			select 'comment', 'rank-' || n || '-' || g, 'issue', 'ACME-' || n, 'mentions'
			from pg_catalog.generate_series(7, 1006) n cross join lateral pg_catalog.generate_series(1, n % 50) g
		`)
		execFixture(t, tx, "cite them from blocks", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			select $1::uuid, 'rank-' || n || '-' || g, 'rank-node-' || n || '-' || g, 'issue', 'ACME-' || n, 'mentions', 1
			from pg_catalog.generate_series(7, 1006) n cross join lateral pg_catalog.generate_series(1, (n * 7) % 50) g
		`, document)
	})
	if _, err := database.Pool.Exec(ctx, `vacuum (analyze) refs, block_refs, issues`); err != nil {
		t.Fatalf("vacuum and analyze the link tables: %v", err)
	}
	worker := newBacklinkWorker(t, database, "definition")
	var plan []byte
	worker.at = func(ctx context.Context, point backlinkPoint, tx pgx.Tx, _ string) error {
		if point != backlinkFillRanked {
			return nil
		}
		return tx.QueryRow(ctx, "explain (format json) "+backlinkFillRankSQL, worker.Definition).Scan(&plan)
	}
	if _, err := worker.fillRank(ctx); err != nil {
		t.Fatalf("rank the fill's issues: %v", err)
	}
	type node struct {
		Type     string `json:"Node Type"`
		Strategy string `json:"Strategy"`
		Relation string `json:"Relation Name"`
		Index    string `json:"Index Name"`
		Plans    []node `json:"Plans"`
	}
	var plans []struct {
		Plan node `json:"Plan"`
	}
	if err := json.Unmarshal(plan, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the rank's plan (%v):\n%s", err, plan)
	}
	indexes := map[string]string{"refs": "refs_to", "block_refs": "block_refs_to_source"}
	read := map[string]bool{}
	var outline strings.Builder
	// walk answers whether a scan of a link table is under at, and whether link rows leave at
	// before any aggregate has counted them.
	var walk func(at node, depth int) (links, uncounted bool)
	walk = func(at node, depth int) (links, uncounted bool) {
		fmt.Fprintf(&outline, "%s%s %s %s %s\n", strings.Repeat("  ", depth), at.Type, at.Strategy, at.Relation, at.Index)
		if index, ok := indexes[at.Relation]; ok {
			links, uncounted = true, true
			read[at.Relation] = true
			if at.Index != index {
				t.Errorf("the rank reads %s by a %s of index %q, not through its index of targets %s", at.Relation, at.Type, at.Index, index)
			}
		}
		for _, child := range at.Plans {
			childLinks, childUncounted := walk(child, depth+1)
			links, uncounted = links || childLinks, uncounted || childUncounted
		}
		if at.Type == "Aggregate" && at.Strategy == "Hashed" && links {
			t.Errorf("the rank hashes in an aggregate over a scan of a link table, where it should count each key from its index in order")
		}
		if at.Type == "Sort" && uncounted {
			t.Errorf("the rank sorts the link rows before it counts them, where it should read them in key order from their index")
		}
		if at.Type == "Aggregate" {
			uncounted = false
		}
		return links, uncounted
	}
	walk(plans[0].Plan, 0)
	for relation := range indexes {
		if !read[relation] {
			t.Errorf("the rank's plan reads no %s", relation)
		}
	}
	t.Logf("the rank's plan:\n%s", outline.String())
}

// TestHotWriteDuringFill holds a write into the issue the fill counts at that moment: the fill
// stands after it has counted ACME-3, the first of its order, and before its store, while a write
// citing ACME-3 commits without waiting for it; the fill stores what its snapshot held, leaves the
// write's mark and ends, and once the mark loop settles ACME-3's stored count is Q. n-fill-passes
// holds a write into an issue the fill has counted while N = 4 fill passes stand at the gate after
// their claims: the mark loop counts it, and its stored count is Q(NULL) with the write before any
// of the 4 is let go.
func TestHotWriteDuringFill(t *testing.T) {
	t.Parallel()
	database := newFillSeed(t)
	var comment string
	commitBacklinkWrite(t, database, func(tx pgx.Tx) { comment = createReferenceComment(t, tx, "ACME-1") })
	worker := newBacklinkWorker(t, database, "definition")
	before := baseBacklinkCount(t, database.Pool, "ACME-3", nil)
	mark := lastMark(t, database.Pool)
	wrote := false
	worker.at = func(ctx context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
		if point != backlinkCountAfterCount || issue != "ACME-3" || wrote {
			return nil
		}
		wrote = true
		done := make(chan error, 1)
		go func() {
			_, err := database.Pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-3', 'mentions')`, comment)
			done <- err
		}()
		return testwait.Receive(t, "the write into ACME-3 to commit while the fill counts it", done)
	}
	if round := fillRound(t, worker); !round.ended {
		t.Error("the fill's round did not end the fill")
	}
	if !wrote {
		t.Fatal("the fill never counted ACME-3")
	}
	requireBacklinkQChanged(t, database, "ACME-3", nil, before)
	if parts := storedBacklinkParts(t, database.Pool, "ACME-3", worker.Definition); parts[""] != before {
		t.Errorf("the fill's count of ACME-3 stored %v, want the count its snapshot held, %d", parts, before)
	}
	if _, issueMarks := backlinkOwed(t, database.Pool, worker.Definition); issueMarks != 0 {
		t.Errorf("the fill left %d issue marks, want none: it took no raw mark", issueMarks)
	}
	if marks := markIDsAbove(t, database.Pool, mark); len(marks) != 1 {
		t.Errorf("the write into ACME-3 left the raw marks %v, want its one for the mark loop", marks)
	}
	worker.at = nil
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)

	t.Run("n-fill-passes", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		database := newFillSeed(t)
		var comment string
		commitBacklinkWrite(t, database, func(tx pgx.Tx) { comment = createReferenceComment(t, tx, "ACME-1") })
		fill := newBacklinkWorker(t, database, "definition")
		marks := &BacklinkWorker{Pool: database.Pool, Definition: fill.Definition, Process: "backlink-test-marks", Logger: fill.Logger, build: fill.build}
		gate := holdFillPasses(fill, func(issue string) bool { return issue == "ACME-3" }, nil)
		run := startFillRound(t, fill, 4, gate.open)
		held := gate.awaitStanding(t, 4, run)
		if parts := storedBacklinkParts(t, database.Pool, "ACME-3", fill.Definition); len(parts) == 0 {
			t.Fatalf("with 4 fill passes at the gate holding %q, the fill stored no count of ACME-3, the first of its order", held)
		}
		before := baseBacklinkCount(t, database.Pool, "ACME-3", nil)
		if _, err := database.Pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-3', 'mentions')`, comment); err != nil {
			t.Fatalf("cite ACME-3 while 4 fill passes stand at the gate: %v", err)
		}
		requireBacklinkQChanged(t, database, "ACME-3", nil, before)
		if _, err := marks.Pass(ctx); err != nil {
			t.Fatalf("a pass of the mark loop while 4 fill passes stand at the gate: %v", err)
		}
		if parts, want := storedBacklinkParts(t, database.Pool, "ACME-3", fill.Definition), baseBacklinkCount(t, database.Pool, "ACME-3", nil); parts[""] != want {
			t.Errorf("while 4 fill passes stood at the gate holding %q, the mark loop stored ACME-3's parts %v, want its first part Q(NULL) with the write, %d", held, parts, want)
		}
		gate.open()
		run.wait(t)
		settleBacklinks(t, database, marks)
		requireBacklinkCountsAreQ(t, database, fill.Definition, backlinkReaders)
	})
}

// TestHeldIssuesAreNotCountedUntilReleased holds the issue hold (HoldBacklinkIssues) over the fill's
// seed, each case on a database of its own:
//
//   - held-from-start: with ACME-3 held before the worker starts, as a test process starts with
//     DISPATCH_TEST_BACKLINK_HOLD_ISSUES, and a write that marks it, the fill and the mark loop
//     count every issue but ACME-3, which has no stored count and keeps its mark, and the fill does
//     not end; once the hold is released ACME-3 is counted, its stored count Q(NULL), and the fill
//     then ends;
//   - held-while-running: once the fill has ended and the worker settled, ACME-3 is held, and then
//     ACME-7, a key that names no issue yet, by a second hold beside the first, as POST
//     /api/v1/_test/backlink-hold holds keys; a write that cites ACME-3 and ACME-2, makes ACME-7
//     and cites it is taken and counted but for the two held issues: ACME-2's stored count reaches
//     Q(NULL) while ACME-3's stays the count before the write and ACME-7 has none, each keeping its
//     marks; once every key is freed both are counted, Q(NULL);
//   - release-one-key: with ACME-3 and ACME-5 held and a write that cites both, freeing ACME-3
//     alone, as DELETE /api/v1/_test/backlink-hold with a body frees it, counts ACME-3 and keeps
//     ACME-5 held, its stored count the one before the write and its marks kept; ACME-3 is then
//     held no more, and freeing every key counts ACME-5.
//
//nolint:paralleltest // the hold (HoldBacklinkIssues) is a package variable every worker of the test process reads, its cases' too.
func TestHeldIssuesAreNotCountedUntilReleased(t *testing.T) {
	t.Run("held-from-start", func(t *testing.T) {
		database := newFillSeed(t)
		HoldBacklinkIssues([]string{"ACME-3"})
		t.Cleanup(func() { ReleaseBacklinkIssues() })
		worker := newBacklinkWorker(t, database, "definition")
		commitBacklinkWrite(t, database, func(tx pgx.Tx) {
			execFixture(t, tx, "cite ACME-3", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-3', 'mentions')`,
				createReferenceComment(t, tx, "ACME-1"))
		})
		testwait.Eventually(t, "every issue but the held one to hold a stored count", func() bool {
			if _, err := worker.Pass(context.Background()); err != nil {
				t.Fatalf("a pass of the mark loop: %v", err)
			}
			fillRound(t, worker)
			for _, key := range slices.Sorted(maps.Keys(fillLinks)) {
				if _, stored := storedBacklinkParts(t, database.Pool, key, worker.Definition)[""]; !stored && key != "ACME-3" {
					return false
				}
			}
			return true
		})
		if parts := storedBacklinkParts(t, database.Pool, "ACME-3", worker.Definition); len(parts) != 0 {
			t.Errorf("the held ACME-3 has the stored parts %v, want none", parts)
		}
		var owed int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from issue_backlink_issue_marks where definition_id = $1 and issue_key = 'ACME-3'
		`, worker.Definition).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		if owed == 0 {
			t.Error("the held ACME-3 kept no mark of the write that cited it")
		}
		if _, ended := fillTimes(t, database, worker.Definition); !ended.IsZero() {
			t.Errorf("the fill ended at %s with the held ACME-3 holding no stored count", ended)
		}

		if !ReleaseBacklinkIssues() {
			t.Fatal("the release found no issue held")
		}
		settleBacklinks(t, database, worker)
		if parts := storedBacklinkParts(t, database.Pool, "ACME-3", worker.Definition); parts[""] != baseBacklinkCount(t, database.Pool, "ACME-3", nil) {
			t.Errorf("once released ACME-3 stores %v, want its first part Q(NULL)", parts)
		}
		if round := fillRound(t, worker); !round.ended {
			t.Error("once ACME-3 was counted the fill's round did not end the fill")
		}
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})

	t.Run("held-while-running", func(t *testing.T) {
		database, worker := filledFillSeed(t)
		t.Cleanup(func() { ReleaseBacklinkIssues() })
		before := storedBacklinkParts(t, database.Pool, "ACME-3", worker.Definition)[""]
		HoldBacklinkIssues([]string{"ACME-3"})
		HoldBacklinkIssues([]string{"ACME-7"})
		commitBacklinkWrite(t, database, func(tx pgx.Tx) {
			for _, key := range []string{"ACME-3", "ACME-2"} {
				execFixture(t, tx, "cite "+key, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', $2, 'mentions')`,
					createReferenceComment(t, tx, "ACME-1"), key)
			}
			createFillIssue(t, tx, "ACME-7")
			execFixture(t, tx, "cite ACME-7", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-7', 'mentions')`,
				createReferenceComment(t, tx, "ACME-6"))
		})
		requireBacklinkQChanged(t, database, "ACME-3", nil, before)
		passWhileHeld(t, database, worker, "ACME-3", "ACME-7")
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders, "ACME-1", "ACME-2", "ACME-4", "ACME-5", "ACME-6")
		if parts := storedBacklinkParts(t, database.Pool, "ACME-3", worker.Definition); parts[""] != before {
			t.Errorf("the held ACME-3 stores %v, want its first part the %d it held before the write: the second hold freed the first", parts, before)
		}
		if parts := storedBacklinkParts(t, database.Pool, "ACME-7", worker.Definition); len(parts) != 0 {
			t.Errorf("ACME-7, held before it was made, has the stored parts %v, want none", parts)
		}

		if !ReleaseBacklinkIssues() {
			t.Fatal("the release found no issue held")
		}
		settleBacklinks(t, database, worker)
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})

	t.Run("release-one-key", func(t *testing.T) {
		database, worker := filledFillSeed(t)
		t.Cleanup(func() { ReleaseBacklinkIssues() })
		before := map[string]int{}
		for _, key := range []string{"ACME-3", "ACME-5"} {
			before[key] = storedBacklinkParts(t, database.Pool, key, worker.Definition)[""]
		}
		HoldBacklinkIssues([]string{"ACME-3", "ACME-5"})
		commitBacklinkWrite(t, database, func(tx pgx.Tx) {
			for _, key := range []string{"ACME-3", "ACME-5"} {
				execFixture(t, tx, "cite "+key, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', $2, 'mentions')`,
					createReferenceComment(t, tx, "ACME-1"), key)
			}
		})
		for _, key := range []string{"ACME-3", "ACME-5"} {
			requireBacklinkQChanged(t, database, key, nil, before[key])
		}
		passWhileHeld(t, database, worker, "ACME-3", "ACME-5")

		if !ReleaseBacklinkIssues("ACME-3") {
			t.Fatal("freeing ACME-3 found it held no more")
		}
		passWhileHeld(t, database, worker, "ACME-5")
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders, "ACME-3")
		if parts := storedBacklinkParts(t, database.Pool, "ACME-5", worker.Definition); parts[""] != before["ACME-5"] {
			t.Errorf("ACME-5, still held, stores %v, want its first part the %d it held before the write: freeing ACME-3 freed it too", parts, before["ACME-5"])
		}
		if ReleaseBacklinkIssues("ACME-3") {
			t.Error("freeing ACME-3 a second time found it held")
		}

		if !ReleaseBacklinkIssues() {
			t.Fatal("the release found no issue held")
		}
		settleBacklinks(t, database, worker)
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	})
}

// filledFillSeed is the fill's seed (newFillSeed) with a worker whose fill has ended and which has
// settled: every issue's stored count Q.
func filledFillSeed(t *testing.T) (*store.Store, *BacklinkWorker) {
	t.Helper()
	database := newFillSeed(t)
	worker := newBacklinkWorker(t, database, "definition")
	fillToTheEnd(t, worker)
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
	return database, worker
}

// passWhileHeld passes worker's mark loop until it has taken every raw mark and every issue mark
// it owes is of one of held, the issues the hold keeps it from counting, each of which must keep
// one: a held issue is skipped and keeps its marks, and no other waits on it.
func passWhileHeld(t *testing.T, database *store.Store, worker *BacklinkWorker, held ...string) {
	t.Helper()
	slices.Sort(held)
	testwait.Eventually(t, fmt.Sprintf("the mark loop to count every issue but the held %v", held), func() bool {
		if _, err := worker.Pass(context.Background()); err != nil {
			t.Fatalf("a pass of the mark loop: %v", err)
		}
		untaken, _ := backlinkOwed(t, database.Pool, worker.Definition)
		return untaken == 0 && slices.Equal(issuesMarked(t, database, worker.Definition), held)
	})
}

// issuesMarked is every issue definition holds an issue mark of, in key order.
func issuesMarked(t *testing.T, database *store.Store, definition string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select distinct issue_key from issue_backlink_issue_marks where definition_id = $1 order by issue_key
	`, definition)
	if err != nil {
		t.Fatalf("read the issues definition %s holds a mark of: %v", definition, err)
	}
	marked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the issues definition %s holds a mark of: %v", definition, err)
	}
	return marked
}
