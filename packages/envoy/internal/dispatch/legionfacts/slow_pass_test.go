package legionfacts

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// TestASlowPassReadsTheObservationsThatArrivedWhileItRanAndStampsTheCursor: a pass can take
// minutes, as one that catches up a backlog does, and the Legion state intake goes on writing
// observations while it runs, each stamped by its daemon after the moment the pass began. Each
// page reads the clock again right before it reads its page of the observations (readPages) and
// holds only an observation stamped after that reading, so an observation that arrived while the
// pass ran, and committed before its page read the observations, is an input of that page: it
// moves its issue's row, the pass holds nothing back, and the observations cursor, whose stamp
// moves only with a pass that ends holding none, takes the moment that page read the observations
// at. The board's header reads the cursors' age from their oldest stamp (CursorAge), and the
// events cursor keeps the moment the pass began, so the age after such a pass is the length of
// the pass, and not the time since the last pass that held nothing.
//
// The history is the rig's two trees, read whole by a first pass. The second pass begins a minute
// later and takes two minutes: the clock's first reading, the pass's moment, answers the minute it
// began; right after that reading a daemon's observation of an open issue, stamped 30 s after the
// pass began, commits, and the clock moves to the end of the pass, which every later reading
// answers.
//
// Negative control: with the hold decided by the moment the pass reads once at its start, as it
// was before the fix (readPage handing readPages a clock that answers ran, the pass's moment), the
// observation stamped 30 s after that moment is held, the pass says it held an input back, the
// open issue's row stays as it was, and the observations cursor's stamp stays at the first pass's
// moment: this test fails.
func TestASlowPassReadsTheObservationsThatArrivedWhileItRanAndStampsTheCursor(t *testing.T) {
	t.Parallel()
	run := newConsumer(t, 2)
	run.pass(t)
	settled := run.cursors(t)[observationsCursor].updatedAt

	open := run.fixture.Open[0]
	began := run.at.Add(time.Minute)
	arrived, ended := began.Add(30*time.Second), began.Add(2*time.Minute)
	run.at = began
	first := true
	run.sched.now = func() time.Time {
		if !first {
			return run.at
		}
		first = false
		run.observe(t, open, legion.FieldPhase, legion.PhaseTesting, arrived)
		run.at = ended
		return began
	}

	changed, heldBack := passHolding(t, run)
	if first {
		t.Fatalf("the pass at %s never read its clock, so no observation arrived while it ran", began.UTC())
	}
	read := observationID(t, run, open)
	if heldBack {
		t.Errorf("the pass that began at %s and ended at %s says it held an input back: the observation of %s (id %d) stamped %s, which arrived while it ran, is held",
			began.UTC(), ended.UTC(), open, read, arrived.UTC())
	}
	stored := run.rows(t)[open]
	if !slices.Contains(changed, open) {
		t.Errorf("the pass that began at %s changed %v, which does not hold %s: the observation of it (id %d) stamped %s, which arrived while the pass ran, moved no row",
			began.UTC(), changed, open, read, arrived.UTC())
	}
	want := computedWhole(t, run)[open]
	want.UpdatedAt = stored.UpdatedAt
	if difference := rowDifference(stored, want); difference != "" {
		t.Errorf("the stored row of %s is not the row a computation of %s whole answers at %s, the moment its page read the observations at: %s",
			open, run.fixture.Project, ended.UTC(), difference)
	}
	heads, cursors := run.feedHeads(t), run.cursors(t)
	for _, name := range []string{observationsCursor, observationsAheadCursor} {
		if at := cursors[name].position; at != heads[name] {
			t.Errorf("after the pass that met the observation at %d the %s cursor stands at %d, want its feed's head %d", read, name, at, heads[name])
		}
	}
	if stamped := cursors[observationsCursor].updatedAt; !stamped.Equal(ended) {
		t.Errorf("after the pass that began at %s the observations cursor is stamped %s, want %s, the moment its page read the observations at; the last pass that held nothing ran at %s",
			began.UTC(), stamped.UTC(), ended.UTC(), settled.UTC())
	}
	if stamped := cursors[eventsCursor].updatedAt; !stamped.Equal(began) {
		t.Errorf("after the pass that began at %s the events cursor is stamped %s, want the pass's moment %s", began.UTC(), stamped.UTC(), began.UTC())
	}
	age := cursorAge(t, run)
	if age != ended.Sub(began) {
		t.Errorf("at %s, the end of the pass that began at %s, the facts are %s old, want %s, the length of the pass; the last pass that held nothing before it ran at %s, %s earlier",
			ended.UTC(), began.UTC(), age, ended.Sub(began), settled.UTC(), ended.Sub(settled))
	}
	t.Logf("a pass that began at %s and ended at %s met the observation of %s (id %d) stamped %s, which arrived while it ran: it changed %v, held an input back %t, stamped the observations cursor %s and read the facts %s old",
		began.UTC(), ended.UTC(), open, read, arrived.UTC(), changed, heldBack, cursors[observationsCursor].updatedAt.UTC(), age)
}

// TestAnObservationCommittedAfterItsPageReadItsMomentIsHeld: a page's moment is the last reading
// of the clock before it reads its page of the observations (readPages), so an observation that
// commits after that reading, stamped after it, and before the page's statement runs is one the
// statement reads and no input of the page: the page holds it (readObservationPage), as it holds
// a row a daemon whose clock leads Dispatch's stamped ahead. The pass says it held an input back,
// so the loop asks for another soon (runPass); the observations cursor stands below the held row
// and keeps the stamp of the last pass that held none, so the cursors' age grows with the hold;
// and the held row moves no row until a page whose moment has passed it reads it. This is what
// the fix must still hold: a moment read for each page reads the observations that arrived while
// the pass ran (TestASlowPassReadsTheObservationsThatArrivedWhileItRanAndStampsTheCursor), and no
// page names an issue for an input newer than the moment its rows are of.
//
// The history is the rig's four trees, one open issue each, read whole by a first pass. At every
// reading of the second pass's clock an observation of the next open issue commits, stamped a
// millisecond after the moment that reading answers, and the clock moves on a minute: the
// observations keep arriving while the pass runs, each just after a reading of the clock. The one
// committed right after the page read its moment is stamped after that moment, is read by the
// statement that reads the observations, and is the last the clock committed; every earlier one
// is stamped before that moment. The check reads the page's moment from the cursor of the
// observations read ahead (its at), so it counts no readings of the clock. Before the fix the
// pass's first reading decided the hold of every page, so every observation the clock committed
// was held and this test failed there too; what it guards is the hold the fix keeps.
func TestAnObservationCommittedAfterItsPageReadItsMomentIsHeld(t *testing.T) {
	t.Parallel()
	run := newConsumer(t, 4)
	run.pass(t)
	settled := run.cursors(t)[observationsCursor].updatedAt
	run.at = run.at.Add(time.Minute)
	before := run.rows(t)

	type arrival struct {
		id       int64
		issue    string
		observed time.Time
	}
	describe := func(arrivals []arrival) string {
		described := make([]string, 0, len(arrivals))
		for _, one := range arrivals {
			described = append(described, fmt.Sprintf("%s (id %d) stamped %s", one.issue, one.id, one.observed.UTC()))
		}
		return "[" + strings.Join(described, ", ") + "]"
	}
	arrivals := []arrival{}
	run.sched.now = func() time.Time {
		m := run.at
		if len(arrivals) == len(run.fixture.Open) {
			t.Fatalf("the pass read its clock %d times, more than the %d open issues it has to observe, one at each reading", len(arrivals)+1, len(run.fixture.Open))
		}
		issue := run.fixture.Open[len(arrivals)]
		observed := m.Add(time.Millisecond)
		run.observe(t, issue, legion.FieldPhase, legion.PhaseTesting, observed)
		arrivals = append(arrivals, arrival{id: observationID(t, run, issue), issue: issue, observed: observed})
		run.at = m.Add(time.Minute)
		return m
	}

	changed, heldBack := passHolding(t, run)
	if !heldBack {
		t.Errorf("the pass whose clock committed the observations %s says it held no input back", describe(arrivals))
	}
	var moment time.Time
	if err := run.database.Pool.QueryRow(t.Context(), `select at from issue_facts_cursor where name = $1`, observationsAheadCursor).Scan(&moment); err != nil {
		t.Fatalf("read the moment the page read the observations at: %v", err)
	}
	late := []arrival{}
	for _, one := range arrivals {
		if one.observed.After(moment) {
			late = append(late, one)
		}
	}
	if len(late) != 1 || late[0].id != arrivals[len(arrivals)-1].id {
		t.Fatalf("the page read the observations at %s, and of the observations the clock committed, %s, those stamped after it are %s; want exactly the last one committed",
			moment.UTC(), describe(arrivals), describe(late))
	}
	held := late[0]
	if want := moment.Add(time.Millisecond); !held.observed.Equal(want) {
		t.Errorf("the held observation of %s (id %d) is stamped %s, want %s, a millisecond after the moment %s its page read the observations at",
			held.issue, held.id, held.observed.UTC(), want.UTC(), moment.UTC())
	}
	heads, cursors := run.feedHeads(t), run.cursors(t)
	through := cursors[observationsCursor].position
	if through != held.id-1 {
		t.Errorf("the pass that held the observation at %d left the observations cursor at %d, want %d, the id below it", held.id, through, held.id-1)
	}
	if at := cursors[observationsAheadCursor].position; at != held.id || at != heads[observationsAheadCursor] {
		t.Errorf("the pass that read the observation at %d left the cursor of the rows read ahead at %d, want that id, the feed's head %d", held.id, at, heads[observationsAheadCursor])
	}
	for _, one := range arrivals[:len(arrivals)-1] {
		if one.id > through {
			t.Errorf("the observation of %s (id %d) stamped %s, before the page's moment %s, stands above the observations cursor at %d",
				one.issue, one.id, one.observed.UTC(), moment.UTC(), through)
		}
	}
	if stamped := cursors[observationsCursor].updatedAt; !stamped.Equal(settled) {
		t.Errorf("the pass that held the observation at %d stamped the observations cursor %s, want %s, the last pass that held nothing", held.id, stamped.UTC(), settled.UTC())
	}
	if slices.Contains(changed, held.issue) || !sameRow(run.rows(t)[held.issue], before[held.issue]) {
		t.Errorf("the pass changed %v and %s's row from the observation at %d stamped %s, after the moment %s its page read the observations at",
			changed, held.issue, held.id, held.observed.UTC(), moment.UTC())
	}

	run.at = held.observed.Add(time.Minute)
	run.sched.now = func() time.Time { return run.at }
	later, heldBack := passHolding(t, run)
	if heldBack {
		t.Errorf("the pass at %s, past the held observation of %s (id %d) stamped %s, says it held an input back", run.at.UTC(), held.issue, held.id, held.observed.UTC())
	}
	if !slices.Contains(later, held.issue) {
		t.Errorf("the pass at %s, past the held observation of %s (id %d) stamped %s, changed %v, which does not hold %s",
			run.at.UTC(), held.issue, held.id, held.observed.UTC(), later, held.issue)
	}
	heads, cursors = run.feedHeads(t), run.cursors(t)
	for _, name := range []string{observationsCursor, observationsAheadCursor} {
		if at := cursors[name].position; at != heads[name] {
			t.Errorf("after the pass past the held observation the %s cursor stands at %d, want its feed's head %d", name, at, heads[name])
		}
	}
	if stamped := cursors[observationsCursor].updatedAt; !stamped.Equal(run.at) {
		t.Errorf("after the pass at %s, which held nothing, the observations cursor is stamped %s, want %s", run.at.UTC(), stamped.UTC(), run.at.UTC())
	}
	t.Logf("the clock committed %s; the page that read the observations at %s held %s (id %d) alone, changed %v and left the observations cursor at %d stamped %s; the pass at %s read it and changed %v",
		describe(arrivals), moment.UTC(), held.issue, held.id, changed, through, settled.UTC(), run.at.UTC(), later)
}

// TestAPassWhoseClockMovesWritesTheRowsOfAPassAtOneMoment: each page of a pass computes its rows
// as of a moment of its own (readPages), so a pass of many pages computes at many moments, each
// later than the pass's start. An open issue's row is closed at the newest input its facts read
// (metrics.ProjectFactsClosed), and no input arrives while this pass runs, so the moments its
// pages compute at move no fact: the rows it writes are the rows a pass at one moment writes,
// which is the moment every page of a pass computed at before the fix, and the rows every pass
// test of this package holds the stored rows to (storedRowsAreTheWholeComputation). updated_at is
// the write's own moment and no fact.
//
// The history is the rig's three trees, read whole by a first pass. A minute later each open
// issue has a phase observation and the first of them an event, all committed before the pass
// and stamped before its start; the rows a computation of the whole project answers at that start
// are what the pass must write. The pass reads one row of each feed a page (schedule.page), so it
// reads many pages, and its clock moves a minute on at each reading, so each page reads a moment
// of its own.
func TestAPassWhoseClockMovesWritesTheRowsOfAPassAtOneMoment(t *testing.T) {
	t.Parallel()
	run := newConsumer(t, 3)
	run.pass(t)
	run.at = run.at.Add(time.Minute)
	for _, open := range run.fixture.Open {
		run.observe(t, open, legion.FieldPhase, legion.PhaseTesting, run.at.Add(-time.Second))
	}
	run.writeEvent(t, run.fixture.Open[0], "implementer", "issue.updated", `{"status":"in_progress"}`, run.at.Add(-time.Minute))
	want := computedWhole(t, run)

	start := run.at
	run.sched.page = 1
	readings := 0
	run.sched.now = func() time.Time {
		readings++
		m := run.at
		run.at = m.Add(time.Minute)
		return m
	}

	changed, heldBack := passHolding(t, run)
	if heldBack {
		t.Errorf("the pass that began at %s, after every input it read, says it held an input back", start.UTC())
	}
	// The pass reads its moment once, and each page reads its own; the observations alone, one a
	// page, take a page each and a page after the last full one.
	if least := len(run.fixture.Open) + 2; readings < least {
		t.Errorf("the pass of one-row pages read its clock %d times, want at least %d: one for the pass and one for each of the %d pages its %d observations take, so the check above read fewer pages than it needs",
			readings, least, len(run.fixture.Open)+1, len(run.fixture.Open))
	}
	storedRowsAreTheWholeComputation(t, run, want,
		fmt.Sprintf("the pass of one-row pages whose clock moved a minute on at each of its %d readings from %s", readings, start.UTC()))
	heads, cursors := run.feedHeads(t), run.cursors(t)
	for _, name := range []string{eventsCursor, observationsCursor, observationsAheadCursor} {
		if at := cursors[name].position; at != heads[name] {
			t.Errorf("after the pass of one-row pages the %s cursor stands at %d, want its feed's head %d", name, at, heads[name])
		}
	}
	t.Logf("a pass of one-row pages read its clock %d times from %s to %s, each page a moment of its own, changed %v and wrote the rows of a pass at %s",
		readings, start.UTC(), run.at.Add(-time.Minute).UTC(), changed, start.UTC())
}
