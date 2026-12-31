package legionfacts

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/legiontest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// testBuild is the build every test's loop runs under: one string for one process, as a build
// is (Deps.Build), and never the empty string, which the loop refuses (run). A check that needs
// a second build writes that build into the project's record (build_whole_read_test.go's
// otherBuild) or runs a second loop under it (roll_test.go), and the check of the build a
// released binary carries starts two stamped binaries rather than one process
// (cmd/dispatch's TestASecondReleaseReadsTheProjectWholeAndRecordsItsOwnCommit).
const testBuild = "legion-envoy-v0.0.0-test-build"

// consumer is one test's loop: the seeded history, the Deps a pass reads through, and the clock
// each pass runs at, which the test moves rather than the wall clock. A pass at a moment the test
// chose is what lets a check say which rows a change moved, and that the clock moving alone moves
// none.
type consumer struct {
	history
	deps  Deps
	sched schedule
	at    time.Time
}

// newConsumer is a loop over a seeded history of trees trees, whose process started at the
// history's own moment, the moment its first pass runs at.
func newConsumer(t *testing.T, trees int) *consumer {
	t.Helper()
	seeded := seed(t, trees)
	return startConsumer(seeded, testBuild, seeded.now)
}

// startConsumer is a loop of build over the history, with a horizon of its own and inputs it keeps
// of its own (keptInputs), whose process started at the moment given, the moment its first pass
// runs at: the process newConsumer starts, and the second process of a roll, which shares the
// first one's database (roll_test.go).
func startConsumer(seeded history, build string, at time.Time) *consumer {
	run := &consumer{history: seeded, at: at}
	run.deps = Deps{Build: build, Horizon: events.NewHorizon(seeded.database.Pool), kept: newKeptInputs()}
	run.usePool(seeded.database.Pool)
	run.sched = schedule{page: feedPage, now: func() time.Time { return run.at }, started: at}
	return run
}

// usePool makes pool the one the loop's passes read, write and move their changes on.
func (c *consumer) usePool(pool *store.Pool) {
	c.deps.Pool, c.deps.Changes = pool, delivery.NewChangeMover(context.Background(), pool)
}

// restart is the loop's process starting again at the consumer's clock, under the same build:
// what a second process of one release is, which judges every record of a whole read against its
// own start (legionProjects) and holds no input of any issue (keptInputs).
func (c *consumer) restart() {
	c.deps.Horizon = events.NewHorizon(c.database.Pool)
	c.deps.kept = newKeptInputs()
	c.sched.started = c.at
}

// pass makes one pass as of the consumer's clock and answers the keys whose stored rows it
// changed, sorted.
//
// It awaits the event log's safe horizon first, so the pass leaves the events cursor at the log's
// head: a pass reads the horizon once and waits on nothing (pass), so a pass straight after a write
// can read a horizon that stands below it, and then leaves the cursor there. attempt holds the pass
// to saying it held no input back.
func (c *consumer) pass(t *testing.T) []string {
	t.Helper()
	changed, err := c.attempt(t)
	if err != nil {
		t.Fatalf("the Legion facts pass failed: %v", err)
	}
	return changed
}

// attempt is pass, with the failure left to the caller: what a check of a pass that fails reads.
func (c *consumer) attempt(t *testing.T) ([]string, error) {
	t.Helper()
	if _, err := c.deps.Horizon.Await(t.Context()); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}
	changed, heldBack, err := pass(t.Context(), c.deps, c.sched)
	if err != nil {
		return nil, err
	}
	if heldBack {
		t.Errorf("a pass at a moment past every observation says it held an input back")
	}
	slices.Sort(changed)
	return changed, nil
}

// exec runs one statement of a test's own setup.
func (c *consumer) exec(t *testing.T, what, statement string, args ...any) {
	t.Helper()
	if _, err := c.database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// writeEvent writes one event of the issue at the moment given, as a Legion role's session
// wrote it: the actor carries the session title the phase-work rule reads
// (legiontest.SessionActor), so the event is work of that issue.
func (c *consumer) writeEvent(t *testing.T, issue, role, kind, payload string, at time.Time) {
	t.Helper()
	c.writeEventAs(t, issue, legiontest.SessionActor(role, issue), kind, payload, at)
}

// rows is every stored row of the history's project, by issue key, with every column (readWhole).
func (c *consumer) rows(t *testing.T) map[string]Row {
	t.Helper()
	stored, err := readWhole(t.Context(), c.database.Pool, c.fixture.Project)
	if err != nil {
		t.Fatalf("read the stored facts: %v", err)
	}
	return stored
}

// cursor is one row of issue_facts_cursor: where the cursor stands (position) and the moment its
// row is stamped with (updatedAt, its updated_at), which advanceCursors sets for each cursor: the
// events cursor and the roll row carry ran, the moment of the pass that last wrote them, which no
// row is computed at; the cursor of the observations read ahead carries the moment of the last
// page that wrote it, and the observations cursor the moment of the last page of the last pass
// that ended holding none; and the change cursor carries when a page last read the change log to
// its end (delivery.ChangeCursor.ReadAt).
type cursor struct {
	position  int64
	updatedAt time.Time
}

// cursors is every row of issue_facts_cursor, by name, and no entry for a cursor with no row.
func (c *consumer) cursors(t *testing.T) map[string]cursor {
	t.Helper()
	rows, err := c.database.Pool.Query(t.Context(), `select name, position, updated_at from issue_facts_cursor`)
	if err != nil {
		t.Fatalf("read the cursors: %v", err)
	}
	defer rows.Close()
	cursors := map[string]cursor{}
	for rows.Next() {
		var name string
		var at cursor
		if err := rows.Scan(&name, &at.position, &at.updatedAt); err != nil {
			t.Fatalf("read the cursors: %v", err)
		}
		cursors[name] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the cursors: %v", err)
	}
	return cursors
}

// head is where a feed itself stands, which is where a pass that read all of it leaves its
// cursor.
func (c *consumer) head(t *testing.T, statement string) int64 {
	t.Helper()
	var position int64
	if err := c.database.Pool.QueryRow(t.Context(), statement).Scan(&position); err != nil {
		t.Fatalf("read a feed's head (%s): %v", statement, err)
	}
	return position
}

// cursorNames is the four cursors that stand in a feed, each at a position of its feed: the
// cursor rows a pass writes (cursorRows) less the roll row, which stands at no position.
var cursorNames = []string{eventsCursor, observationsCursor, observationsAheadCursor, changesCursor}

// feedHeads is where the feeds stand, by the cursor each is read by: the observations' head for
// both of that feed's cursors, which a pass that holds no observation leaves there.
func (c *consumer) feedHeads(t *testing.T) map[string]int64 {
	t.Helper()
	observations := c.head(t, `select coalesce(max(id), 0) from legion_observations`)
	return map[string]int64{
		eventsCursor:            c.head(t, `select coalesce(max(id), 0) from events`),
		observationsCursor:      observations,
		observationsAheadCursor: observations,
		changesCursor:           c.head(t, `select coalesce(max(seq), 0) from delivery_changes`),
	}
}

// statedSet is the set the pass about to run states for the project: the rows its changes touch
// through the links as they stand (rowsTouchedBy) and the rows of the tree a moved issue left
// (leftTrees), which is rowsToCompute of a page that read no repository move and no move of the
// admission block, read here from the same database at the same moment, over the whole project's
// links (projectLinks) where the pass reads those of its keys' trees alone.
func statedSet(t *testing.T, run *consumer, keys []string, moved map[string]bool) []string {
	t.Helper()
	stated, err := rowsToCompute(t.Context(), run.database.Pool, run.fixture.Project, keys, moved, nil, false,
		projectLinks(t, run.database.Pool, run.fixture.Project))
	if err != nil {
		t.Fatalf("read the set the pass states: %v", err)
	}
	return stated
}

// projectLinks is every issue of the project by the issue above it by the one tree step
// (legion.TreeAbove), "" for an issue nothing stands above, read whole (metrics.ProjectTreeLinks,
// which metrics' TestTheScopeWalkInTheDatabaseIsTheScopeOfTheWholeProject holds to the whole
// read's links). It reads neither the scope walk the pass reads its links by
// (metrics.TreeLinksOf) nor rowsTouchedBy, so a check that climbs or descends it states something
// of both.
func projectLinks(t *testing.T, pool *store.Pool, project string) map[string]string {
	t.Helper()
	links, err := metrics.ProjectTreeLinks(t.Context(), pool, project)
	if err != nil {
		t.Fatalf("read the links of %s whole: %v", project, err)
	}
	return links
}

// outside is the keys of got that want does not hold.
func outside(got, want []string) []string {
	left := []string{}
	for _, key := range got {
		if !slices.Contains(want, key) {
			left = append(left, key)
		}
	}
	return left
}

// TestOnePassWritesEveryIssueWithPhaseWorkAndAdvancesEveryCursor: one pass over a seeded project
// writes a row for every issue the rig says carries Legion phase work, and leaves each cursor at
// the head of its own feed. An observation stamped after the moment of the page that reads it is
// no input of that page: the observations' page holds it, the observations cursor stays below it,
// and the pass says it held an input back, and a pass whose pages read at a later moment reads it.
func TestOnePassWritesEveryIssueWithPhaseWorkAndAdvancesEveryCursor(t *testing.T) {
	run := newConsumer(t, 4)
	// A merged pull request of one issue, whose insert the delivery trigger logs as a change,
	// so the third feed has a row for the pass to read and its cursor a position to move to.
	run.exec(t, "seed a merged pull request", `
		insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, issue_key)
		values ('cybermonklabs/legion', 1, 'A pull request', 'https://example.test/pull/1', 'alice', $1, $2, $3)
	`, run.at.Add(-2*time.Hour), run.at.Add(-time.Hour), run.fixture.Keys[1])

	changed := run.pass(t)
	stored := run.rows(t)

	for _, key := range run.fixture.PhaseWork {
		if _, has := stored[key]; !has {
			t.Errorf("%s carries Legion phase work and the pass stored no row for it", key)
		}
	}
	for _, key := range run.fixture.NoPhaseWork {
		if row, has := stored[key]; has {
			t.Errorf("%s has the stored row %s, and no Legion role worked it", key, show(row))
		}
	}
	if len(stored) != len(run.fixture.PhaseWork) {
		t.Errorf("the pass stored %d rows, want the %d issues with Legion phase work", len(stored), len(run.fixture.PhaseWork))
	}
	// A cursor stands at its feed's head once the pass has read it, with one exception the facts
	// feed makes for itself: the pass's own write appends an issue_facts change row for every row
	// it wrote, after it read that feed, so the delivery_changes head runs ahead of the cursor by
	// exactly those rows. Nothing is lost, and the second pass below is the proof: it reads them,
	// keeps none, writes nothing and brings every cursor to its head.
	heads, cursors := run.feedHeads(t), run.cursors(t)
	for _, name := range cursorNames {
		at, has := cursors[name]
		switch {
		case !has:
			t.Errorf("the %s cursor has no row after a pass", name)
		case at.position > heads[name]:
			t.Errorf("the %s cursor stands at %d, past its feed's head %d", name, at.position, heads[name])
		case at.position < heads[name] && name != changesCursor:
			t.Errorf("the %s cursor stands at %d, want its feed's head %d", name, at.position, heads[name])
		case at.position == 0:
			t.Errorf("the %s cursor stands at 0, so the pass read none of that feed", name)
		case !at.updatedAt.Equal(run.at):
			t.Errorf("the %s cursor is stamped %s, want %s, which every reading of this still clock answers: the moment of the pass and of each of its pages",
				name, at.updatedAt.UTC(), run.at.UTC())
		}
	}
	if rewritten := run.pass(t); len(rewritten) != 0 {
		t.Errorf("a second pass with nothing moved rewrote %d rows, want none: %v", len(rewritten), rewritten)
	}
	settled, afterwards := run.feedHeads(t), run.cursors(t)
	for _, name := range cursorNames {
		if afterwards[name].position != settled[name] {
			t.Errorf("after a second pass the %s cursor stands at %d, want its feed's head %d",
				name, afterwards[name].position, settled[name])
		}
	}

	// An observation of an open issue a minute after the moment the next pass computes at.
	open := run.fixture.Open[0]
	run.observe(t, open, legion.FieldPhase, legion.PhaseTesting, run.at.Add(time.Minute))
	before := run.rows(t)[open]
	if _, err := run.deps.Horizon.Await(t.Context()); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}
	early, heldBack, err := pass(t.Context(), run.deps, run.sched)
	if err != nil {
		t.Fatalf("the pass before the observation's moment failed: %v", err)
	}
	if !heldBack {
		t.Errorf("the pass at %s met an observation of %s at %s and says it held no input back", run.at.UTC(), open, run.at.Add(time.Minute).UTC())
	}
	if at := run.cursors(t)[observationsCursor].position; at != settled[observationsCursor] {
		t.Errorf("the pass at %s moved the observations cursor to %d, past the observation after its moment; want it at %d",
			run.at.UTC(), at, settled[observationsCursor])
	}
	if slices.Contains(early, open) || !sameRow(run.rows(t)[open], before) {
		t.Errorf("the pass at %s changed %v and %s's row from an observation after its moment", run.at.UTC(), early, open)
	}
	run.at = run.at.Add(2 * time.Minute)
	later := run.pass(t)
	if !slices.Contains(later, open) {
		t.Errorf("the pass after the observation's moment changed %v, which does not hold %s", later, open)
	}
	if at, head := run.cursors(t)[observationsCursor].position, run.feedHeads(t)[observationsCursor]; at != head {
		t.Errorf("after the pass past the observation's moment the observations cursor stands at %d, want its feed's head %d", at, head)
	}
	t.Logf("one pass: %d issues seeded, %d with Legion phase work, %d rows stored, %d rows changed; cursors events=%d observations=%d delivery_changes=%d; an observation of %s after the moment held the observations cursor at %d until a pass past it changed %v",
		len(run.fixture.Keys), len(run.fixture.PhaseWork), len(stored), len(changed),
		cursors[eventsCursor].position, cursors[observationsCursor].position, cursors[changesCursor].position,
		open, settled[observationsCursor], later)
}

// TestAnEventChangesTheIssuesRowAndItsAncestorsAndNoRowOutsideThatSet: an event on one issue
// moves that issue's row and its ancestors' rows, because an issue's hours carry the time it
// waited while a child worked, and moves no row outside that set. The clock moves ten minutes
// between the two passes, and that moves no row: an open issue's row is closed at the newest input
// its facts read (metrics.ProjectFactsClosed), so the change's own rows are the only rows that
// can move.
//
// The event is a role session's first write on the follow-up a person filed, which no Legion
// role had worked: the issue carries Legion phase work from that event on, so the pass gives it
// the row a reader takes for "Legion worked this issue". The write is a status write that takes
// the follow-up out of `triage`, where it was filed: an hour in `triage` is out of the workflow,
// outside its work time (dispatch://INFRA-1077's 9f994275a7), so a follow-up worked while still
// in `triage` makes its root wait on nothing.
func TestAnEventChangesTheIssuesRowAndItsAncestorsAndNoRowOutsideThatSet(t *testing.T) {
	run := newConsumer(t, 3)
	run.pass(t)
	if _, had := run.rows(t)[run.fixture.NoPhaseWork[0]]; had {
		t.Fatalf("%s has a stored row before any role worked it", run.fixture.NoPhaseWork[0])
	}

	child := run.fixture.NoPhaseWork[0]
	root := run.fixture.Roots[0]
	run.writeEvent(t, child, "implementer", "issue.updated", `{"status":"in_progress"}`, run.at.Add(-10*time.Hour))

	want := statedSet(t, run, []string{child}, nil)
	run.at = run.at.Add(10 * time.Minute)
	changed := run.pass(t)
	strayed := outside(changed, want)

	if !slices.Contains(changed, child) {
		t.Errorf("the event is on %s and the pass changed %v, which does not hold it", child, changed)
	}
	if !slices.Contains(changed, root) {
		t.Errorf("%s is the root above the event's issue and the pass left its row alone; it changed %v", root, changed)
	}
	if len(strayed) > 0 {
		t.Errorf("the pass changed %d rows outside the set the change touches: %v", len(strayed), strayed)
	}
	if !slices.Equal(want, []string{root, child}) && !slices.Equal(want, []string{child, root}) {
		t.Errorf("the set the change touches is %v, want the issue %s and its root %s alone", want, child, root)
	}
	t.Logf("an event on %s: the set it touches is %v (%d keys), %d rows changed (%v), %d of them outside that set",
		child, want, len(want), len(changed), changed, len(strayed))
}

// TestAMovedParentLinkChangesTheMovedIssuesSubtree: an issue whose parent link moved changes its
// own row, its new ancestors' rows and the rows of its whole subtree, because the root and the
// tree depth of every issue below it moved with the link. The moved issue is the second tree's
// root, whose subtree is two levels deep: its reviewed child is first moved under its implemented
// child. The rows the move changes, and the root and the depth each of them stores after it, are
// written out by hand from the rig's trees.
func TestAMovedParentLinkChangesTheMovedIssuesSubtree(t *testing.T) {
	run := newConsumer(t, 3)
	run.pass(t)

	// The second tree: its root, then its implemented, reviewed, open and no-measured-work
	// children; its last child, which no Legion role worked, holds no row.
	under := run.fixture.Roots[0]
	moved, implemented, reviewed, open, instant := run.fixture.Keys[6], run.fixture.Keys[7], run.fixture.Keys[8], run.fixture.Keys[9], run.fixture.Keys[10]
	if moved != run.fixture.Roots[1] {
		t.Fatalf("the second tree's first key is %s, not its root %s", moved, run.fixture.Roots[1])
	}
	run.exec(t, "move the reviewed child under the implemented one", `update issues set parent_key = $1 where key = $2`, implemented, reviewed)
	run.writeEvent(t, reviewed, "architect", "issue.updated", `{"changed":["parent"]}`, run.at.Add(-2*time.Hour))
	run.at = run.at.Add(time.Minute)
	run.pass(t)
	if stood := run.rows(t)[reviewed]; stood.Tree != moved || stood.TreeDepth != 2 {
		t.Fatalf("%s stands under %s and stores the root %s at depth %d, want %s at depth 2", reviewed, implemented, stood.Tree, stood.TreeDepth, moved)
	}
	before := run.rows(t)

	run.exec(t, "move a root under another", `update issues set parent_key = $1 where key = $2`, under, moved)
	run.writeEvent(t, moved, "architect", "issue.updated", `{"changed":["parent"]}`, run.at.Add(-time.Hour))
	run.at = run.at.Add(time.Minute)
	changed := run.pass(t)
	after := run.rows(t)

	// The moved root now stands one link below the root it moved under, its children two and its
	// reviewed child three, each storing that root; the root it moved under stays a root.
	depths := map[string]int{under: 0, moved: 1, implemented: 2, open: 2, instant: 2, reviewed: 3}
	for key, depth := range depths {
		is, stored := after[key]
		switch {
		case !stored:
			t.Errorf("%s holds no row after the move", key)
		case is.Tree != under || is.TreeDepth != depth:
			t.Errorf("%s stores the root %s at depth %d after the move, want %s at depth %d", key, is.Tree, is.TreeDepth, under, depth)
		}
	}
	if !after[under].Root || after[moved].Root {
		t.Errorf("after the move %s reads as a root %t and %s %t, want true and false", under, after[under].Root, moved, after[moved].Root)
	}
	for _, key := range []string{moved, implemented, reviewed, open, instant} {
		if !slices.Contains(changed, key) {
			t.Errorf("%s is the moved root or in its subtree and the pass left its row alone; it changed %v", key, changed)
		}
	}
	if strayed := outside(changed, slices.Sorted(maps.Keys(depths))); len(strayed) > 0 {
		t.Errorf("the pass changed %d rows outside the moved root, its subtree and the root it moved under: %v", len(strayed), strayed)
	}
	t.Logf("%s moved under %s with a subtree two levels deep: the pass changed %d rows (%v); the moved root's depth went %d to %d and its reviewed child's %d to %d",
		moved, under, len(changed), changed, before[moved].TreeDepth, after[moved].TreeDepth, before[reviewed].TreeDepth, after[reviewed].TreeDepth)
}

// TestAChildMovedBetweenClosedRootsChangesBothRootsRows: an issue moved from one tree to
// another takes its hours with it, so the root it left stops counting the time it waited while
// that issue worked and the root it joined starts. Both roots are closed, and no pass computes a
// row its inputs did not name, so a pass that stated the new tree alone would leave the old
// root's row wrong for good.
func TestAChildMovedBetweenClosedRootsChangesBothRootsRows(t *testing.T) {
	run := newConsumer(t, 3)
	run.pass(t)
	before := run.rows(t)

	from, to := run.fixture.Roots[1], run.fixture.Roots[0]
	child := run.fixture.Keys[7]
	for _, key := range []string{from, to, child} {
		if before[key].ClosedAt == nil {
			t.Fatalf("%s is open, and this check needs the two roots and the child closed", key)
		}
	}
	if before[child].Tree != from {
		t.Fatalf("%s stands under %s before the move, want %s", child, before[child].Tree, from)
	}

	run.exec(t, "move a child to another tree", `update issues set parent_key = $1 where key = $2`, to, child)
	run.writeEvent(t, child, "architect", "issue.updated", `{"changed":["parent"]}`, run.at.Add(-time.Hour))

	want := statedSet(t, run, []string{child}, map[string]bool{child: true})
	changed := run.pass(t)
	strayed := outside(changed, want)
	after := run.rows(t)

	if after[child].Tree != to {
		t.Errorf("%s moved to %s and its stored root is %s", child, to, after[child].Tree)
	}
	if !slices.Contains(changed, to) {
		t.Errorf("%s is the root %s moved to and the pass left its row alone; it changed %v", to, child, changed)
	}
	if !slices.Contains(changed, from) {
		t.Errorf("%s is the root %s left and the pass left its row alone; it changed %v", from, child, changed)
	}
	if !slices.Contains(want, from) {
		t.Errorf("the set the pass stated is %v, which does not hold the root %s left", want, from)
	}
	if len(strayed) > 0 {
		t.Errorf("the pass changed %d rows outside the set it stated: %v", len(strayed), strayed)
	}
	// Each of the two roots now holds the row a whole read of the project computes after the move.
	whole, _, err := ComputeProject(t.Context(), run.database.Pool, run.fixture.Project, run.at)
	if err != nil {
		t.Fatalf("compute the project whole after the move: %v", err)
	}
	checked := 0
	for _, row := range whole {
		if row.Issue != from && row.Issue != to {
			continue
		}
		checked++
		// The write's own moment is no fact: a rewrite at the moment of the row before it stores
		// a microsecond past it (upsert).
		row.UpdatedAt = after[row.Issue].UpdatedAt
		if difference := rowDifference(after[row.Issue], row); difference != "" {
			t.Errorf("%s, a root the move touched, stores a row a whole read of the project does not compute: %s", row.Issue, difference)
		}
	}
	if checked != 2 {
		t.Errorf("a whole read of the project computes %d of the two roots %s and %s", checked, from, to)
	}
	t.Logf("%s moved from %s to %s, both closed: the pass stated %v (%d keys), %d rows changed (%v), %d of them outside that set; the child's stored root went %s to %s, the root it left holds %v and the root it joined %v, each as a whole read computes it",
		child, from, to, want, len(want), len(changed), changed, len(strayed),
		before[child].Tree, after[child].Tree, after[from].PhaseHours, after[to].PhaseHours)
}

// TestAPassWithNoInputMovingWritesNoRowOpenOrClosed: with no input moving, passes ten minutes,
// two hours and three days after the first write no row, open or closed, and log no change of the
// facts, because a row is closed at the newest input its facts read and no clock moves it
// (metrics.ProjectFactsClosed). The open issue's facts still grow: a read ten minutes on answers
// its work hours grown by ten minutes at the rate its row stores, and its last moment of work at
// the read's clock, while a closed issue reads as stored.
func TestAPassWithNoInputMovingWritesNoRowOpenOrClosed(t *testing.T) {
	run := newConsumer(t, 3)
	run.pass(t)
	before := run.rows(t)
	logged := run.factsChanges(t)

	open := run.fixture.Open[0]
	closed := ""
	for _, key := range run.fixture.PhaseWork {
		if !slices.Contains(run.fixture.Open, key) && !slices.Contains(run.fixture.Roots, key) &&
			!slices.Contains(run.fixture.NoMeasuredWork, key) {
			closed = key
			break
		}
	}
	if closed == "" {
		t.Fatal("the rig wrote no closed issue with measured work, so this check has nothing to hold still")
	}
	if rate := before[open].Growth["work_hours"]; rate != 1 {
		t.Fatalf("%s is open and its row stores a work-hours growth of %g, want 1: this check reads the growth of an issue at work", open, rate)
	}
	if len(before[closed].Growth) != 0 {
		t.Errorf("%s is closed and its row stores the growth %v, want none", closed, before[closed].Growth)
	}

	started := run.at
	for _, later := range []time.Duration{10 * time.Minute, 2 * time.Hour, 72 * time.Hour} {
		run.at = started.Add(later)
		if changed := run.pass(t); len(changed) != 0 {
			t.Errorf("a pass %s on with no input moving changed %d rows: %v", later, len(changed), changed)
		}
	}
	after := run.rows(t)
	moved := 0
	for key, was := range before {
		if difference := rowDifference(after[key], was); difference != "" {
			moved++
			t.Errorf("%s moved over passes with no input moving: %s", key, difference)
		}
	}
	if more := run.factsChanges(t) - logged; more != 0 {
		t.Errorf("passes with no input moving logged %d issue_facts changes, want none", more)
	}

	readAt, tenOn := started, started.Add(10*time.Minute)
	first, err := readStored(t.Context(), run.database.Pool, run.fixture.Project, readAt)
	if err != nil {
		t.Fatalf("read the facts at %s: %v", readAt, err)
	}
	second, err := readStored(t.Context(), run.database.Pool, run.fixture.Project, tenOn)
	if err != nil {
		t.Fatalf("read the facts at %s: %v", tenOn, err)
	}
	grew := second[open].WorkHours - first[open].WorkHours
	if math.Abs(grew-tenOn.Sub(readAt).Hours()) > 1e-3 {
		t.Errorf("%s is open and its work hours read %g then %g ten minutes on, a growth of %g, want %g",
			open, first[open].WorkHours, second[open].WorkHours, grew, tenOn.Sub(readAt).Hours())
	}
	if last := second[open].WorkLastAt; last == nil || !last.Equal(tenOn) {
		t.Errorf("%s is open and at work, and its last moment of work reads %v at %s, want the read's clock", open, utc(last), tenOn.UTC())
	}
	if !sameRow(second[closed], first[closed]) {
		t.Errorf("%s is closed and its row read ten minutes on moved:\n\tgot  %s\n\twant %s", closed, show(second[closed]), show(first[closed]))
	}
	t.Logf("three passes with no input moving, %s to %s on: %d rows of %d moved and %d changes logged; %s (open) reads %g work hours then %g ten minutes on, %s (closed) reads as stored",
		10*time.Minute, 72*time.Hour, moved, len(after), run.factsChanges(t)-logged, open, first[open].WorkHours, second[open].WorkHours, closed)
}

// factsChanges is how many changes of kind issue_facts the change log and its outbox hold, which
// a write of a stored row records (migration 20261117100002).
func (c *consumer) factsChanges(t *testing.T) int {
	t.Helper()
	var count int
	if err := c.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from delivery_changes where kind = 'issue_facts')
		     + (select count(*) from delivery_changes_pending where kind = 'issue_facts')
	`).Scan(&count); err != nil {
		t.Fatalf("count the issue_facts changes: %v", err)
	}
	return count
}

// TestAPassDrainsTheChangesItsWriteLeftPending (R7): the triggers of issue_facts and
// issue_filings record their changes in the outbox (delivery_changes_pending) and take no lock,
// and the pass moves them into the change log once its transaction has committed
// (writePass, Deps.Changes), with no drain by anyone else. After the first pass, a whole
// read, and after a pass that an event moves, the outbox holds nothing, and the change log holds
// one issue_facts change for each row the pass changed, naming the project and that row's issue.
func TestAPassDrainsTheChangesItsWriteLeftPending(t *testing.T) {
	run := newConsumer(t, 2)
	pending := func() int {
		t.Helper()
		var count int
		if err := run.database.Pool.QueryRow(t.Context(), `select count(*) from delivery_changes_pending`).Scan(&count); err != nil {
			t.Fatalf("count the outbox's changes: %v", err)
		}
		return count
	}
	// logged is the issue of each issue_facts change of the project the change log holds after seq.
	logged := func(seq int64) ([]string, int64) {
		t.Helper()
		rows, err := run.database.Pool.Query(t.Context(), `
			select ref, seq from delivery_changes where kind = 'issue_facts' and repo = $1 and seq > $2 order by ref`,
			run.fixture.Project, seq)
		if err != nil {
			t.Fatalf("read the issue_facts changes after %d: %v", seq, err)
		}
		refs, head := []string{}, seq
		var ref string
		var at int64
		if _, err := pgx.ForEachRow(rows, []any{&ref, &at}, func() error {
			refs, head = append(refs, ref), max(head, at)
			return nil
		}); err != nil {
			t.Fatalf("read the issue_facts changes after %d: %v", seq, err)
		}
		return refs, head
	}
	if left := pending(); left != 0 {
		t.Fatalf("the outbox holds %d changes before any pass, so this test cannot tell what the pass left there", left)
	}

	whole := run.pass(t)
	if len(whole) == 0 {
		t.Fatal("the first pass changed no row, so it left nothing in the outbox to drain: this test examined nothing")
	}
	if left := pending(); left != 0 {
		t.Errorf("the first pass wrote %d rows and left %d changes in the outbox", len(whole), left)
	}
	moved, head := logged(0)
	if !slices.Equal(moved, whole) {
		t.Errorf("after the first pass the change log holds issue_facts changes of %v, want one of each row it changed, %v", moved, whole)
	}

	open := run.fixture.Open[0]
	run.writeEvent(t, open, "implementer", "issue.updated", `{"status":"in_progress"}`, run.at.Add(-time.Minute))
	run.at = run.at.Add(time.Minute)
	narrow := run.pass(t)
	if !slices.Contains(narrow, open) {
		t.Fatalf("the pass after an event on %s changed %v, which does not hold it: this test examined nothing", open, narrow)
	}
	if left := pending(); left != 0 {
		t.Errorf("the pass after an event wrote %d rows and left %d changes in the outbox", len(narrow), left)
	}
	if after, _ := logged(head); !slices.Equal(after, narrow) {
		t.Errorf("after the pass after an event the change log gained issue_facts changes of %v, want one of each row it changed, %v", after, narrow)
	}
	t.Logf("the first pass changed %d rows and the pass after an event %d; the outbox held nothing after either, and the change log held one issue_facts change of each changed row",
		len(whole), len(narrow))
}

// TestABackfillOverAnEmptiedTableRestoresEveryRow: a project whose last whole computation
// answered rows and which holds none now has lost them to something this loop did not do, and
// no narrow pass can name a row that is not there, so the pass reads the project whole
// (legionProjects, over the mark that whole read wrote). An emptied table is that case, and the
// rows it restores are the rows it held.
func TestABackfillOverAnEmptiedTableRestoresEveryRow(t *testing.T) {
	run := newConsumer(t, 3)
	run.pass(t)
	before := run.rows(t)
	if len(before) == 0 {
		t.Fatal("the first pass stored no row, so this check has nothing to restore")
	}

	run.exec(t, "empty the facts", `delete from issue_facts`)
	changed := run.pass(t)
	after := run.rows(t)

	if len(after) != len(before) {
		t.Errorf("the backfill restored %d rows, want the %d it held", len(after), len(before))
	}
	for key, was := range before {
		is, has := after[key]
		if !has {
			t.Errorf("the backfill restored no row for %s", key)
			continue
		}
		if !sameRow(is, was) {
			t.Errorf("the backfill restored %s as\n\tgot  %s\n\twant %s", key, show(is), show(was))
		}
	}
	t.Logf("a backfill over an emptied table: %d rows held, %d restored, %d of them written by the backfill",
		len(before), len(after), len(changed))
}

// TestAPassThatFailsPartWayLeavesItsCursorsWhereTheyWere: a cursor moves in the transaction that
// wrote the rows it covers, so a write that fails leaves every cursor where the last committed
// pass left it, and the next pass reads the same rows again.
func TestAPassThatFailsPartWayLeavesItsCursorsWhereTheyWere(t *testing.T) {
	run := newConsumer(t, 2)
	run.pass(t)
	before := run.cursors(t)

	// A trigger that refuses every write of a row: the pass computes its rows, the write of the
	// first of them fails, and the cursors it would have moved are in that transaction.
	run.refuseRowWrites(t)
	run.writeEvent(t, run.fixture.Open[0], "implementer", "comment.created", `{}`, run.at.Add(-time.Hour))
	run.at = run.at.Add(10 * time.Minute)

	changed, err := run.attempt(t)
	if err == nil {
		t.Fatalf("the pass over a table that refuses every write answered no error, and changed %v", changed)
	}
	after := run.cursors(t)

	if len(after) != len(before) {
		t.Errorf("the failed pass left %d cursor rows, want the %d the pass before it wrote", len(after), len(before))
	}
	for name, was := range before {
		is := after[name]
		if is.position != was.position {
			t.Errorf("the failed pass moved the %s cursor from %d to %d", name, was.position, is.position)
		}
		if !is.updatedAt.Equal(was.updatedAt) {
			t.Errorf("the failed pass stamped the %s cursor %s, from %s", name, is.updatedAt.UTC(), was.updatedAt.UTC())
		}
	}
	t.Logf("a pass that failed part way: %d cursors held at events=%d observations=%d delivery_changes=%d, stamped %s; the error was: %v",
		len(after), after[eventsCursor].position, after[observationsCursor].position,
		after[changesCursor].position, after[eventsCursor].updatedAt.UTC(), err)
}

// refuseRowWrites installs a trigger that refuses every write of a row, so a pass computes its
// rows and the write of the first of them fails, and answers the statement that drops it again.
func (c *consumer) refuseRowWrites(t *testing.T) string {
	t.Helper()
	c.exec(t, "refuse every write of a row", `
		create function refuse_issue_facts() returns trigger language plpgsql as $$
		begin raise exception 'this write is refused'; end $$;
		create trigger refuse_issue_facts before insert on issue_facts
		for each row execute function refuse_issue_facts()
	`)
	return `drop trigger refuse_issue_facts on issue_facts`
}

// TestAFailedPassAsksForAnotherARetryOn: a pass that fails leaves its cursors where they were, so
// the event whose wake started it is still unread, and the pass as the loop runs it (runPass)
// asks for the next one PassRetry on, by the wall clock the loop's timer runs on, rather than
// leave that event to an unrelated wake. Once the write is accepted again, that pass reads the
// event and writes its row.
func TestAFailedPassAsksForAnotherARetryOn(t *testing.T) {
	run := newConsumer(t, 2)
	run.pass(t)
	open := run.fixture.Open[0]
	accept := run.refuseRowWrites(t)
	run.at = run.at.Add(10 * time.Minute)
	run.writeEvent(t, open, "implementer", "issue.updated", `{"status":"in_progress"}`, run.at.Add(-time.Minute))
	if _, err := run.deps.Horizon.Await(t.Context()); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}

	asked := time.Now()
	due := runPass(t.Context(), run.deps, run.sched, heldBackoff(PassRetry), clock.Real())
	answered := time.Now()
	if due.Before(asked.Add(PassRetry)) || due.After(answered.Add(PassRetry)) {
		t.Errorf("the loop's pass over a table that refuses every write asks for its next %s after it was asked for, want PassRetry (%s) after it answered",
			due.Sub(asked), PassRetry)
	}

	run.exec(t, "accept every write of a row again", accept)
	run.at = run.at.Add(PassRetry)
	retried := run.pass(t)
	if !slices.Contains(retried, open) {
		t.Errorf("the pass the failed one asked for changed %v, which does not hold %s, whose event the failed pass left unread", retried, open)
	}
	t.Logf("a failed pass asked for its next %s after it began, PassRetry on, and that pass changed %d rows, %s among them",
		due.Sub(asked).Round(time.Millisecond), len(retried), open)
}

func (c *consumer) openLowerWrite(t *testing.T, issue, role string, at time.Time) (pgx.Tx, int64) {
	t.Helper()
	open, err := c.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the write that stays open: %v", err)
	}
	t.Cleanup(func() { _ = open.Rollback(context.Background()) })
	// The write takes its transaction id before it draws its event id, as Broker.Append does: the
	// writer invariant events.Horizon's proof rests on.
	if _, err := open.Exec(t.Context(), `select pg_current_xact_id()`); err != nil {
		t.Fatalf("take the open write's transaction id: %v", err)
	}
	var id int64
	if err := open.QueryRow(t.Context(), `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		values ($1, (select coalesce(max(seq), 0) + 1 from events where issue_key = $1),
		        'issue.updated', $2::jsonb, '{"status":"in_progress"}', false, $3)
		returning id`, issue, legiontest.SessionActor(role, issue), at).Scan(&id); err != nil {
		t.Fatalf("write an event of %s in the write that stays open: %v", issue, err)
	}
	return open, id
}

func (c *consumer) startLoop(t *testing.T) (stop func()) {
	t.Helper()
	return c.startLoopWokenBy(t, hubtest.Wakes(t, c.database, events.EventsChannel)[0])
}

func (c *consumer) startLoopWokenBy(t *testing.T, wake <-chan struct{}) (stop func()) {
	t.Helper()
	deps, sched, at := c.deps, c.sched, c.at
	deps.Leases = storetest.Leases(t, c.database.Pool)
	deps.Events = wake
	sched.now = func() time.Time { return at }
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		run(ctx, deps, sched)
	}()
	stop = func() {
		cancel()
		testwait.Receive(t, "the loop to return once its context ended", stopped)
	}
	t.Cleanup(stop)
	testwait.Until(t, "the loop's first pass to stamp the events cursor at "+at.String(), func() (time.Time, bool) {
		stamped := c.cursors(t)[eventsCursor].updatedAt
		return stamped, stamped.Equal(at)
	})
	return stop
}

const factsActWithin = time.Second

// TestAPassActsOnACommittedEventWhileALowerWriteIsOpen: a write of one issue draws an event id and
// stays open, which holds the safe horizon below every later id. An event of another issue moves
// that issue's row within a second all the same, both in a running loop and in one that starts while
// the write is open, and the stored cursor stays below the open write's id. The loop that starts
// again reads that event a second time and writes no row for it. Once the write commits, its event
// moves its row too, and the cursor passes it. The first event after the loop's start, before any
// write is held open, is held to the same second.
func TestAPassActsOnACommittedEventWhileALowerWriteIsOpen(t *testing.T) {
	c := newConsumer(t, 2)
	c.at = c.at.Add(10 * time.Minute)
	held, other := c.fixture.Open[0], c.fixture.Open[1]
	meter := testwait.StartStallMeter(t)
	movesWithin := func(issue, what string, write func()) {
		t.Helper()
		before := c.rows(t)[issue]
		write()
		committed := time.Now()
		testwait.Until(t, what+" to move the row of "+issue, func() (Row, bool) {
			row := c.rows(t)[issue]
			return row, !sameRow(row, before)
		})
		testwait.OnTimeWithin(t, meter, what, committed, factsActWithin, 0)
	}

	stop := c.startLoop(t)
	movesWithin(other, "the first event after a quiet start", func() {
		c.writeEvent(t, other, "implementer", "issue.updated", `{"status":"in_progress"}`, c.at.Add(-2*time.Minute))
	})
	open, low := c.openLowerWrite(t, held, "implementer", c.at.Add(-time.Minute))
	movesWithin(other, "an event above an open write", func() {
		c.writeEvent(t, other, "implementer", "issue.updated", `{"status":"in_progress"}`, c.at.Add(-time.Minute))
	})
	requireBelow := func(when string) {
		t.Helper()
		if at := c.cursors(t)[eventsCursor].position; at >= low {
			t.Fatalf("%s the stored events cursor stands at %d, at or above the open write's event %d", when, at, low)
		}
	}
	requireBelow("after an event above an open write")
	stop()

	written, rows := c.factsChanges(t), c.rows(t)
	c.at = c.at.Add(time.Minute)
	c.restart()
	c.startLoop(t)
	requireBelow("after a restart")
	if again := c.factsChanges(t); again != written {
		t.Errorf("the loop that started again and read the event a second time wrote %d changes of rows, want none", again-written)
	}
	if !maps.EqualFunc(c.rows(t), rows, sameRow) {
		t.Errorf("the loop that started again and read the event a second time left other rows than it found")
	}
	movesWithin(other, "an event above an open write, in a loop that started while it was open", func() {
		c.writeEvent(t, other, "tester", "issue.updated", `{"status":"testing"}`, c.at.Add(-time.Second))
	})
	requireBelow("after an event above an open write in the second loop")

	movesWithin(held, "the event of the write that was open", func() {
		if err := open.Commit(t.Context()); err != nil {
			t.Fatalf("commit the write that stayed open: %v", err)
		}
	})
	head := c.head(t, `select max(id) from events`)
	testwait.Until(t, fmt.Sprintf("the stored events cursor to reach the log's head %d", head), func() (int64, bool) {
		at := c.cursors(t)[eventsCursor].position
		return at, at == head
	})
}

// TestTheEventsCursorPassesAnEventOnceTheWriteBelowItRollsBackWithNoWake: one wake brings the pass
// that acts on an event while a write below it is open, so the stored cursor stays below that
// write's id. That pass asks for another, which reads the change rows the first one wrote and asks
// again. The one after it finds nothing to read, is idle, stands below the event as well and asks
// too. The write then rolls back. It leaves no event, so nothing wakes the loop, and the cursor
// reaches the event all the same.
func TestTheEventsCursorPassesAnEventOnceTheWriteBelowItRollsBackWithNoWake(t *testing.T) {
	seeded := seed(t, 2)
	c := startConsumer(seeded, stampedTestBuild, seeded.now)
	c.at = c.at.Add(10 * time.Minute)
	held, other := c.fixture.Open[0], c.fixture.Open[1]
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	wake := make(chan struct{}, 1)
	c.startLoopWokenBy(t, wake)

	open, low := c.openLowerWrite(t, held, "implementer", c.at.Add(-time.Minute))
	before := c.rows(t)[other]
	c.writeEvent(t, other, "implementer", "issue.updated", `{"status":"in_progress"}`, c.at.Add(-time.Minute))
	event := c.head(t, `select max(id) from events`)
	wake <- struct{}{}
	testwait.Until(t, "the event above the open write to move the row of "+other, func() (Row, bool) {
		row := c.rows(t)[other]
		return row, !sameRow(row, before)
	})
	moved := len(recorder.Records())
	testwait.Until(t, "an idle pass below the open write, which the pass that took the event asked for", func() (int, bool) {
		logged := recorder.Records()[moved:]
		return len(logged), slices.ContainsFunc(logged, func(record slog.Record) bool {
			return record.Message == passEndLine && lineAttrs(record)["idle"].Bool()
		})
	})
	if at := c.cursors(t)[eventsCursor].position; at >= low {
		t.Fatalf("while the write is open the stored events cursor stands at %d, at or above its event %d", at, low)
	}
	if err := open.Rollback(t.Context()); err != nil {
		t.Fatalf("roll back the write that stayed open: %v", err)
	}
	testwait.Until(t, fmt.Sprintf("the stored events cursor to reach the event %d with no wake", event), func() (int64, bool) {
		at := c.cursors(t)[eventsCursor].position
		return at, at == event
	})
}

// TestAPassActsWhileAWriteHoldsTheChangeLog: a pull request's write holds the change log's lock and
// stands at its commit. Each event of another issue moves that issue's row within a second all the
// same: a pass that left its changes waiting for the lock has ended, so the loop takes the next
// event, and once the loop stops the loop of a second process takes the one after. The write's own
// change moves its issue's row once it commits, and each change that waited is in the log once.
func TestAPassActsWhileAWriteHoldsTheChangeLog(t *testing.T) {
	process := func(run *consumer) *consumer {
		ctx, stop := context.WithCancel(context.Background())
		mover := delivery.NewChangeMover(ctx, run.database.Pool)
		testcleanup.Add(t, func() {
			stop()
			testwait.Returns(t, "a process's move of the waiting changes to end", mover.Close)
		})
		run.deps.Changes = mover
		return run
	}
	first := process(newConsumer(t, 2))
	first.at = first.at.Add(10 * time.Minute)
	credited, other := first.fixture.Open[0], first.fixture.Open[1]
	merged := first.at.Add(-time.Hour).Truncate(time.Microsecond)
	created := merged.Add(-time.Hour)
	pr := delivery.DeliveryPullRequest{Repo: "acme/widgets", Number: 9001, Title: "feat: held", URL: "https://github.com/acme/widgets/pull/9001",
		Author: "octocat", CreatedAt: &created, MergedAt: &merged}
	if err := delivery.UpsertPullRequest(t.Context(), first.database.Pool, pr); err != nil {
		t.Fatalf("store the pull request: %v", err)
	}
	meter := testwait.StartStallMeter(t)
	eventMoves := func(run *consumer, what, role, payload string, before time.Duration) {
		t.Helper()
		stood := run.rows(t)[other]
		run.writeEvent(t, other, role, "issue.updated", payload, run.at.Add(-before))
		committed := time.Now()
		testwait.Until(t, what+" to move the row of "+other, func() (Row, bool) {
			row := run.rows(t)[other]
			return row, !sameRow(row, stood)
		})
		testwait.OnTimeWithin(t, meter, what, committed, factsActWithin, 0)
	}

	stop := first.startLoop(t)
	if row := first.rows(t)[credited]; row.MergedAt != nil {
		t.Fatalf("%s's row already holds the merge %s, so this test examines nothing", credited, row.MergedAt)
	}
	head, err := delivery.ChangesHead(t.Context(), first.database.Pool)
	if err != nil {
		t.Fatalf("read the change log's head: %v", err)
	}
	write := deliverytest.HoldPullRequestWrite(t, first.database, pr, credited)
	eventMoves(first, "an event while a write holds the change log", "implementer", `{"status":"in_progress"}`, 2*time.Minute)
	eventMoves(first, "the next event, after a pass whose changes wait", "tester", `{"status":"testing"}`, time.Minute)
	deliverytest.AwaitChangeLogTurn(t, first.database)
	stop()

	second := process(startConsumer(first.history, testBuild, first.at.Add(time.Minute)))
	second.startLoop(t)
	eventMoves(second, "an event in a second process, while the first one's move waits", "reviewer", `{"status":"needs_review"}`, time.Second)
	waiting, err := delivery.WaitingChanges(t.Context(), first.database.Pool)
	if err != nil || len(waiting) == 0 {
		t.Fatalf("the changes that wait while the write holds the log = %d, %v; want those of the passes", len(waiting), err)
	}
	if logged, err := delivery.ChangesHead(t.Context(), first.database.Pool); err != nil || logged.Seq != head.Seq {
		t.Fatalf("the change log's head while the write holds it = %d, %v; want %d", logged.Seq, err, head.Seq)
	}

	write.Commit(t)
	testwait.Until(t, "the write that held the log to move the row of "+credited, func() (*time.Time, bool) {
		at := second.rows(t)[credited].MergedAt
		return at, sameTime(at, &merged)
	})
	deliverytest.AwaitNoWaitingChange(t, first.database)
	changes, err := delivery.ChangesSince(t.Context(), first.database.Pool, head.Seq, 1000)
	if err != nil {
		t.Fatalf("read the change log after %d: %v", head.Seq, err)
	}
	got, want := 0, 0
	for _, change := range changes {
		if change.Kind == delivery.ChangeKindIssueFacts && change.Ref == other {
			got++
		}
	}
	for _, change := range waiting {
		if change.Kind == delivery.ChangeKindIssueFacts && change.Ref == other {
			want++
		}
	}
	if got != want || want == 0 {
		t.Errorf("the change log gained %d changes of %s's facts, want the %d that waited, once each", got, other, want)
	}
}

// TestAProcessKeepsTheEventsItTookWhileAnotherMovesTheCursors: two processes of one release are both
// woken for as long as an open write holds the safe horizon. Each reads an event above the horizon
// once: the first does not read it again after the second has read it and stamped the cursors.
func TestAProcessKeepsTheEventsItTookWhileAnotherMovesTheCursors(t *testing.T) {
	seeded := seed(t, 2)
	first, second := startConsumer(seeded, testBuild, seeded.now), startConsumer(seeded, testBuild, seeded.now)
	first.pass(t)
	second.pass(t)
	at := seeded.now.Add(10 * time.Minute)
	first.openLowerWrite(t, seeded.fixture.Open[0], "implementer", at.Add(-time.Minute))
	first.writeEvent(t, seeded.fixture.Open[1], "implementer", "issue.updated", `{"status":"in_progress"}`, at.Add(-time.Minute))
	for i, step := range []struct {
		what   string
		run    *consumer
		events int64
	}{
		{"the first process's pass over the event", first, 1},
		{"the second process's pass over the event", second, 1},
		{"the first process's next pass", first, 0},
		{"the second process's next pass", second, 0},
	} {
		step.run.at = at.Add(time.Duration(i) * time.Second)
		recorder := &logtest.Recorder{}
		deps := step.run.deps
		deps.Logger = slog.New(recorder)
		if _, _, err := pass(t.Context(), deps, step.run.sched); err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
		if _, end := passLines(t, step.what, recorder.Records(), false); end.events != step.events {
			t.Errorf("%s read %d events, want %d", step.what, end.events, step.events)
		}
	}
}

// TestTheSetOfRowsOneChangeTouches: the set a change touches (rowsTouchedBy) is the issues named,
// the issues above them and the issues below them, whatever the change was, and a walk up a parent
// chain that loops ends. It is the set the pass computes before it writes; this test checks the
// set alone, and the pass tests above it hold that a pass writes no row outside it
// (TestAnEventChangesTheIssuesRowAndItsAncestorsAndNoRowOutsideThatSet).
func TestTheSetOfRowsOneChangeTouches(t *testing.T) {
	// One tree: ROOT over MIDDLE over LEAF and SIBLING, with OTHER a root of its own, and a
	// pair whose parent links point at each other, which the walk must not follow for ever.
	parents := map[string]string{
		"ROOT": "", "MIDDLE": "ROOT", "LEAF": "MIDDLE", "SIBLING": "MIDDLE",
		"OTHER": "", "LOOP-1": "LOOP-2", "LOOP-2": "LOOP-1",
	}
	for _, check := range []struct {
		what string
		keys []string
		want []string
	}{
		{"an issue and the issues above it", []string{"LEAF"}, []string{"LEAF", "MIDDLE", "ROOT"}},
		{"a root, with the issues below it", []string{"ROOT"}, []string{"LEAF", "MIDDLE", "ROOT", "SIBLING"}},
		{"two issues of one tree", []string{"LEAF", "SIBLING"}, []string{"LEAF", "MIDDLE", "ROOT", "SIBLING"}},
		{"an issue with issues above it and below it", []string{"MIDDLE"},
			[]string{"LEAF", "MIDDLE", "ROOT", "SIBLING"}},
		{"a leaf, which has no issue below it", []string{"SIBLING"},
			[]string{"MIDDLE", "ROOT", "SIBLING"}},
		{"an issue of another tree", []string{"OTHER"}, []string{"OTHER"}},
		{"a parent chain that loops", []string{"LOOP-1"}, []string{"LOOP-1", "LOOP-2"}},
	} {
		got := rowsTouchedBy(check.keys, parents)
		if !slices.Equal(got, check.want) {
			t.Errorf("%s: %v touches %v, want %v", check.what, check.keys, got, check.want)
		}
		t.Logf("%s: %v touches %d rows (%s)", check.what, check.keys, len(got), strings.Join(got, " "))
	}
}

// TestCursorAgeAnswersTheOldestCursor: a database no pass has committed on has no cursor row at
// all. The three cursors are stamped at three moments, the observations' the oldest, so the age
// read is the oldest of them and neither the newest nor the change cursor's.
func TestCursorAgeAnswersTheOldestCursor(t *testing.T) {
	run := newConsumer(t, 1)

	age, has, err := CursorAge(t.Context(), run.database.Pool, run.at)
	if err != nil {
		t.Fatalf("read the cursors' age: %v", err)
	}
	if has {
		t.Errorf("a database no pass has committed on answers an age of %s", age)
	}

	run.pass(t)
	stamps := map[string]time.Duration{eventsCursor: time.Minute, observationsCursor: 3 * time.Minute, changesCursor: 2 * time.Minute}
	for name, earlier := range stamps {
		run.exec(t, "stamp the "+name+" cursor", `update issue_facts_cursor set updated_at = $2 where name = $1`, name, run.at.Add(-earlier))
	}
	age, has, err = CursorAge(t.Context(), run.database.Pool, run.at.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("read the cursors' age: %v", err)
	}
	if !has {
		t.Fatal("a database one pass has committed on answers no age")
	}
	if want := 8 * time.Minute; age != want {
		t.Errorf("five minutes after the pass, with the cursors stamped 1, 3 and 2 minutes before it, the facts are %s old, want the oldest cursor's %s", age, want)
	}
	t.Logf("the cursors' age: none before a pass, and %s five minutes after one whose cursors were stamped %v before it", age, stamps)
}

// loopLatencyBound is how long after an event's commit the loop may take to store the row the
// event moves in TestAnEventAfterTheBootPassMovesItsRowAtOnce: a pass of the rig's size takes well
// under a second, so the bound holds on a loaded machine, and a loop whose MinGap held a pass to
// 10 s after the start of the one before it would take about twice the bound.
const loopLatencyBound = 5 * time.Second

// TestAnEventAfterTheBootPassMovesItsRowAtOnce: the loop as the server runs it (run, under its
// lease), woken by hand as the hub wakes it. An event of an open issue written once the boot pass
// ended wakes the pass that moves the issue's row within loopLatencyBound of the event's commit,
// since nothing holds one pass back from the next (the loop's MinGap is zero).
func TestAnEventAfterTheBootPassMovesItsRowAtOnce(t *testing.T) {
	c := newConsumer(t, 2)
	c.at = c.at.Add(10 * time.Minute)
	open := c.fixture.Open[0]
	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	wake := make(chan struct{}, 1)
	deps := c.deps
	deps.Leases = storetest.Leases(t, c.database.Pool)
	deps.Events = wake
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx, deps, c.sched)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	// ran is how many passes have run: duty.Exclusive logs each one that ran under the lease, as
	// it ends.
	ran := func() int {
		n := 0
		for _, record := range recorder.Records() {
			if record.Message != "dispatch duty: leased pass ran" {
				continue
			}
			record.Attrs(func(attr slog.Attr) bool {
				if attr.Key == "lease" && attr.Value.String() == Lease {
					n++
					return false
				}
				return true
			})
		}
		return n
	}
	testwait.Until(t, "the loop's boot pass to end", func() (int, bool) {
		n := ran()
		return n, n >= 1
	})
	booted := time.Now()

	before := c.rows(t)[open]
	c.writeEvent(t, open, "implementer", "issue.updated", `{"status":"in_progress"}`, c.at.Add(-time.Minute))
	committed := time.Now()
	select {
	case wake <- struct{}{}:
	default:
	}
	moved := testwait.Until(t, "the pass the event of "+open+" woke to move its row", func() (time.Time, bool) {
		if sameRow(c.rows(t)[open], before) {
			return time.Time{}, false
		}
		return time.Now(), true
	})
	latency := moved.Sub(committed)
	if latency > loopLatencyBound {
		t.Errorf("the event of %s, committed %s after the boot pass ended, moved its row %s after its commit, want within %s",
			open, committed.Sub(booted).Round(time.Millisecond), latency.Round(time.Millisecond), loopLatencyBound)
	}
	t.Logf("the event of %s, committed %s after the boot pass ended, moved its row %s after its commit (bound %s), in the loop's pass %d",
		open, committed.Sub(booted).Round(time.Millisecond), latency.Round(time.Millisecond), loopLatencyBound, ran())
}

// TestAPassHoldsTheFreshnessRequirement: a stored row stands no more than Freshness behind the
// event that changed it, at the rig's own population and at four times it. No pass runs on a
// timer and none is held back from the one before it: a commit wakes the loop, whose next pass
// starts as soon as the pass running when the event committed ends, and a process that finds the
// lease held tries again PassRetry later and up to a tenth again. The pass the event waits behind
// and its own pass therefore share Freshness less one retry, 49 s, and the longest such pair is a
// whole read and the pass after an event.
//
// Each size takes two lengths and two reads: the first pass of a new build, which reads the
// project whole (ComputeProject and WriteProject, in the loop's own pass) once per project; one
// pass that reads one event of one open issue, which is what a wake runs; and the read of the
// rows another build wrote (otherBuildsRows), which every first page of the build a project's
// record names makes, timed with none to find, as a settled deployment holds, and with every row
// of the project written by another build, as a roll's first pass can find them.
//
// The rig's own population is 252 issues (legiontest.DefaultTrees trees), and the second size is
// four times it, so a reader sees how the costs grow with the population rather than one number
// at one size. INFRA holds 13,103 issues, and the cost of a whole read at that size is the R8
// Job's (legion/legionbench), which scope.go's legionProjects records.
func TestAPassHoldsTheFreshnessRequirement(t *testing.T) {
	budget := Freshness - (PassRetry + PassRetry/10)
	for _, size := range []struct {
		what  string
		trees int
	}{
		{"the rig's own population", legiontest.DefaultTrees},
		{"four times the rig's population", 4 * legiontest.DefaultTrees},
	} {
		t.Run(size.what, func(t *testing.T) {
			run := newConsumer(t, size.trees)
			project := run.fixture.Project

			// The first pass: it finds no record of a whole read, reads the project whole,
			// records it and leaves the three feeds at their heads, so the pass after the event
			// reads that event alone.
			started := time.Now()
			written := run.pass(t)
			whole := time.Since(started)
			open := run.fixture.Open[0]
			run.writeEvent(t, open, "implementer", "issue.updated", `{"status":"in_progress"}`, run.at.Add(-time.Minute))
			// The horizon is awaited before the timer starts, so the length is the pass's own:
			// the wait is this test's (consumer.pass), which a server's woken pass does not make.
			if _, err := run.deps.Horizon.Await(t.Context()); err != nil {
				t.Fatalf("await the event log's safe horizon: %v", err)
			}
			started = time.Now()
			changed, heldBack, err := pass(t.Context(), run.deps, run.sched)
			woken := time.Since(started)
			if err != nil {
				t.Fatalf("the pass after an event on %s failed: %v", open, err)
			}
			if heldBack {
				t.Errorf("a pass at a moment past every observation says it held an input back")
			}
			if !slices.Contains(changed, open) {
				t.Errorf("the pass after an event on %s changed %v, which does not hold it", open, changed)
			}

			settled, settledRows := timeOtherBuildsRows(t, run)
			run.exec(t, "stamp every row with another build", `update issue_facts set written_build = $1 where project_key = $2`, otherBuild, project)
			rolled, rolledRows := timeOtherBuildsRows(t, run)

			for _, length := range []struct {
				what string
				took time.Duration
			}{{"one whole read", whole}, {"one pass after an event", woken}, {"a whole read and then the pass after an event", whole + woken}} {
				if length.took >= budget {
					t.Errorf("at %d issues %s takes %s, above the %s the pass an event waits behind and its own pass share",
						len(run.fixture.Keys), length.what, length.took.Round(time.Millisecond), budget)
				}
			}
			if settledRows != 0 {
				t.Errorf("with every row of %s written by this build the read of the rows another build wrote answered %d rows, want none", project, settledRows)
			}
			if stored := len(run.rows(t)); rolledRows != stored {
				t.Errorf("with every row of %s written by another build the read answered %d rows, want the %d stored", project, rolledRows, stored)
			}
			t.Logf("over %d issues, %d of them with Legion phase work: one whole read took %s and wrote %d rows; one pass after an event took %s and changed %d rows; against the %s the pass an event waits behind and its own pass share",
				len(run.fixture.Keys), len(run.fixture.PhaseWork), whole.Round(time.Millisecond), len(written),
				woken.Round(time.Millisecond), len(changed), budget)
			t.Logf("the read of the rows another build wrote took %s finding %d rows, and %s finding %d with every row of the project written by another build",
				settled.Round(10*time.Microsecond), settledRows, rolled.Round(10*time.Microsecond), rolledRows)
		})
	}
}

// timeOtherBuildsRows times otherBuildsRows under the consumer's build, best of five, and answers
// how many rows of the history's project it found.
func timeOtherBuildsRows(t *testing.T, run *consumer) (time.Duration, int) {
	t.Helper()
	best, found := time.Duration(0), 0
	for attempt := range 5 {
		started := time.Now()
		other, err := otherBuildsRows(t.Context(), run.database.Pool, run.deps.Build)
		took := time.Since(started)
		if err != nil {
			t.Fatalf("read the rows another build wrote: %v", err)
		}
		if attempt == 0 || took < best {
			best = took
		}
		found = len(other[run.fixture.Project])
	}
	return best, found
}

// readsIssues, readsCurrent and readsProjects are whether a statement reads the table issues, the
// table legion_current and the table projects, by name in its own text: `from issues` or `join
// issues`, `from legion_current` and `from projects`, each the table and not one whose name starts
// with it (issues_parent_key).
var (
	readsIssues   = regexp.MustCompile(`(?i)\b(from|join)\s+issues\b`)
	readsCurrent  = regexp.MustCompile(`(?i)\bfrom\s+legion_current\b`)
	readsProjects = regexp.MustCompile(`(?i)\bfrom\s+projects\b`)
)

// tracedPass is one pass of the consumer on a pool a fresh timedTracer traces: the statements it
// sent, each with the rows it answered, and the keys whose stored rows it changed.
func tracedPass(t *testing.T, run *consumer) ([]timedStatement, []string) {
	t.Helper()
	tracer := &timedTracer{}
	run.usePool(storetest.Traced(t, run.database.Pool, tracer, nil))
	changed := run.pass(t)
	run.usePool(run.database.Pool)
	return tracer.Statements(), changed
}

// TestANarrowPassReadsOnlyTheTouchedTrees: a pass over an observation of one issue reads the
// issues of the tree that issue stands in and the daemon's report of them, and no other issue of
// the project. The rig's two trees each grow to 50 issues: 22 children below each root by their
// parent link, and 22 the daemon reports in the root's tree with no parent link of their own;
// beside them stand 100 issues of the project in no tree of theirs, each its own tree. After the
// whole read, the first tree's root moves its phase, and the pass after it is traced: each
// statement it sends that reads issues answers at most the first tree's 50 issues, each that
// reads legion_current and not issues at most that tree's rows of it and the project's own, under
// legion.AdmissionKey, and the two walks of the scope (metrics.TreeLinksOf and the narrow read's
// issues), known by their text, each answer the tree's 50 issues: the tree the pass computed. A
// pass that read the project whole would answer the project's 200 issues and every row of its
// daemon's report. Then a move of the admission block, which owes every open row, is read whole
// (projectSize.readsWhole): one whole read of the issues and one of the report, no walk for the
// issues, and the stored rows the whole computation (wholeDifference).
func TestANarrowPassReadsOnlyTheTouchedTrees(t *testing.T) {
	t.Parallel()
	run := newConsumer(t, 2)
	project, rootA, rootB := run.fixture.Project, run.fixture.Roots[0], run.fixture.Roots[1]
	for index, root := range []string{rootA, rootB} {
		run.exec(t, "grow the tree of "+root, `
			insert into issues (key, project_key, number, title, status, rank, parent_key, created_by, created_at)
			select $1 || '-' || (600 + $2::int * 100 + n), $1, 600 + $2::int * 100 + n, 'A grown child', 'in_progress',
				lpad((600 + $2::int * 100 + n)::text, 8, '0'), case when n <= 22 then $3 end, '{"kind":"user","id":"alice"}'::jsonb, $4
			from generate_series(1, 44) as n`, project, index, root, run.at.Add(-48*time.Hour))
		run.exec(t, "observe the grown children of "+root, `
			insert into legion_observations (project, issue_key, field, value, observed_at)
			select $1, $1 || '-' || (600 + $2::int * 100 + n), observed.field, observed.value, $4
			from generate_series(1, 44) as n,
				lateral (values ('phase', '"implementing"'::jsonb), ('tree', case when n > 22 then to_jsonb($3::text) end)) as observed (field, value)
			where observed.value is not null`, project, index, root, run.at.Add(-47*time.Hour))
	}
	run.exec(t, "write the issues in no tree of the rig", `
		insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		select $1 || '-' || (1000 + n), $1, 1000 + n, 'An issue of its own', 'in_progress', lpad((1000 + n)::text, 8, '0'),
			'{"kind":"user","id":"alice"}'::jsonb, $2
		from generate_series(1, 100) as n`, project, run.at.Add(-48*time.Hour))
	run.exec(t, "observe the issues in no tree of the rig", `
		insert into legion_observations (project, issue_key, field, value, observed_at)
		select $1, $1 || '-' || (1000 + n), observed.field, observed.value, $2
		from generate_series(1, 100) as n,
			lateral (values ('phase', '"testing"'::jsonb), ('tree', to_jsonb($1 || '-' || (1000 + n)))) as observed (field, value)`,
		project, run.at.Add(-47*time.Hour))
	// Each issue in no tree carries Legion phase work, an event of its implementer's session, so it
	// holds an open row: the rows a move of the admission block owes (openRows).
	for n := 1; n <= 100; n++ {
		key := fmt.Sprintf("%s-%d", project, 1000+n)
		run.writeEvent(t, key, "implementer", "issue.updated", `{"status":"in_progress"}`, run.at.Add(-46*time.Hour))
	}
	treeA := slices.Sorted(maps.Keys(issuesBelow([]string{rootA}, projectLinks(t, run.database.Pool, project))))
	if len(treeA) != 50 {
		t.Fatalf("the first tree holds %d issues (%v), and the rig grew it to 50", len(treeA), treeA)
	}
	var currentRows, projectIssues int64
	if err := run.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from legion_current where project = $1 and (issue_key = any($2) or issue_key = $3)),
			(select count(*) from issues where project_key = $1)`,
		project, treeA, legion.AdmissionKey).Scan(&currentRows, &projectIssues); err != nil {
		t.Fatalf("count the first tree's rows: %v", err)
	}
	if changed := run.pass(t); len(changed) == 0 {
		t.Fatalf("the whole read of %s changed no row", project)
	}
	run.exec(t, "analyze the database", `analyze`)

	run.at = run.at.Add(time.Minute)
	run.observe(t, rootA, legion.FieldPhase, legion.PhaseTesting, run.at.Add(-time.Second))
	statements, changed := tracedPass(t, run)
	if !slices.Contains(changed, rootA) {
		t.Fatalf("the pass after %s's phase moved changed %v, which does not hold it, so it computed nothing to weigh", rootA, changed)
	}
	widest, walks := int64(0), map[string]int64{}
	for _, statement := range statements {
		switch compact := compactSQL(statement.SQL); {
		case strings.HasPrefix(compact, "withrecursiveclimbed") && strings.HasSuffix(compact, "fromscopeorderbykey"):
			walks["the walk of the links (metrics.TreeLinksOf)"] += statement.Rows
		case strings.HasPrefix(compact, "withrecursiveclimbed") && strings.HasSuffix(compact, "fromparentsorderbykey"):
			walks["the walk of the issues (the narrow read's issues)"] += statement.Rows
		}
		switch {
		case readsIssues.MatchString(statement.SQL):
			widest = max(widest, statement.Rows)
			if statement.Rows > int64(len(treeA)) {
				t.Errorf("a statement read %d issues, and the tree the pass touched holds %d of the project's %d: %s",
					statement.Rows, len(treeA), projectIssues, compactSQL(statement.SQL))
			}
		case readsCurrent.MatchString(statement.SQL):
			if statement.Rows > currentRows {
				t.Errorf("a statement read %d rows of legion_current, and the tree the pass touched and the project's own hold %d: %s",
					statement.Rows, currentRows, compactSQL(statement.SQL))
			}
		}
	}
	for _, walk := range []string{"the walk of the links (metrics.TreeLinksOf)", "the walk of the issues (the narrow read's issues)"} {
		if walks[walk] != int64(len(treeA)) {
			t.Errorf("%s answered %d rows, want the touched tree's %d issues", walk, walks[walk], len(treeA))
		}
	}
	t.Logf("the pass sent %d statements; the walks answered %v, the widest read of issues answered %d rows of the project's %d, and legion_current's bound was %d rows",
		len(statements), walks, widest, projectIssues, currentRows)

	// The other side of the choice (projectSize.readsWhole): a move of the admission block owes
	// every open row, the 100 issues in no tree and the rig's own open issues, past wholeReadFloor
	// and past a wholeReadShare-th of the project's rows, so the pass reads the project's issues and
	// the daemon's report whole, walks no tree for them, and writes what the whole computation
	// answers. The block's waiting line names two of the open issues, whose reasons it moves.
	run.at = run.at.Add(time.Minute)
	run.observe(t, legion.AdmissionKey, legion.FieldAdmission, legion.Admission{Waiting: []string{project + "-1002", project + "-1001"}},
		run.at.Add(-time.Second))
	statements, _ = tracedPass(t, run)
	var wholeIssues, wholeCurrent, walked int
	for _, statement := range statements {
		switch compact := compactSQL(statement.SQL); {
		case compact == "selectkey,parent_key,created_at,closed_atfromissueswhereproject_key=$1orderbykey":
			wholeIssues++
		case strings.HasPrefix(compact, "selectissue_key,field,nullif(value,'null'::jsonb),observed_at,coalesce(changed_at,observed_at)fromlegion_currentwhereproject=$1and(value"):
			wholeCurrent++
		case strings.HasPrefix(compact, "withrecursiveclimbed") && strings.HasSuffix(compact, "fromparentsorderbykey"):
			walked++
		}
	}
	if wholeIssues != 1 || wholeCurrent != 1 || walked != 0 {
		var open, computed int64
		if err := run.database.Pool.QueryRow(t.Context(), `select (select count(*) from issue_facts where project_key = $1 and closed_at is null),
			coalesce((select computed_rows from issue_facts_computed where project_key = $1), 0)`, project).Scan(&open, &computed); err != nil {
			t.Fatal(err)
		}
		t.Errorf("the pass after a move of the admission block read the project's issues whole %d times and the daemon's report whole %d times, and walked the trees for its issues %d times; want 1, 1 and 0 (the project holds %d open rows and its last whole read answered %d)",
			wholeIssues, wholeCurrent, walked, open, computed)
		for _, statement := range statements {
			t.Logf("sent, answering %d rows: %.160s", statement.Rows, compactSQL(statement.SQL))
		}
	}
	if difference := wholeDifference(t, run); difference != "" {
		t.Errorf("after the pass that read the project whole for a move of the admission block, the stored rows are not the whole computation:\n%s", difference)
	}
}

// stampedTestBuild is a build a release stamped (releaseCommit), which an idle pass needs: a build
// no release stamped is never idle (idlePass).
const stampedTestBuild = "3663d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"

// idleReads is what an idle pass may not read or write: a project's standing, its stored rows and
// filings, its issues and its daemon's report (`projects`, `issue_facts`, `issue_facts_computed`,
// `issue_filings`, `issues`, `legion_current`), and any write, the cursors' stamps included.
var idleReads = regexp.MustCompile(`(?i)\b(projects|issue_facts|issue_facts_computed|issue_filings|issues|legion_current)\b|^\s*(insert|update|delete|lock)\b`)

// requireIdle runs one traced pass a minute after the last and fails the test unless it was idle:
// no statement idleReads names, no key changed and every cursor row as it stood, its stamp
// included, though the clock moved.
func requireIdle(t *testing.T, run *consumer, what string) {
	t.Helper()
	run.at = run.at.Add(time.Minute)
	before := run.cursors(t)
	statements, changed := tracedPass(t, run)
	for _, statement := range statements {
		if idleReads.MatchString(statement.SQL) {
			t.Errorf("%s: the pass with every feed at its head sent %s", what, compactSQL(statement.SQL))
		}
	}
	if len(changed) != 0 {
		t.Errorf("%s: the pass with every feed at its head changed %v", what, changed)
	}
	if after := run.cursors(t); !sameCursorRows(after, before) {
		t.Errorf("%s: the pass with every feed at its head moved the cursor rows from %v to %v", what, before, after)
	}
	t.Logf("%s: the idle pass sent %d statements", what, len(statements))
}

// requireNotIdle runs one traced pass a minute after the last and fails the test unless it read
// a page: it read the projects Legion works (legionProjects) and stamped its cursor rows. It
// answers the keys the pass changed.
func requireNotIdle(t *testing.T, run *consumer, what string) []string {
	t.Helper()
	run.at = run.at.Add(time.Minute)
	before := run.cursors(t)
	statements, changed := tracedPass(t, run)
	if !slices.ContainsFunc(statements, func(statement timedStatement) bool { return readsProjects.MatchString(statement.SQL) }) {
		t.Errorf("%s: the pass read no project's standing, so it read no page", what)
	}
	if after := run.cursors(t); sameCursorRows(after, before) {
		t.Errorf("%s: the pass left every cursor row as it stood, so it wrote no page", what)
	}
	return changed
}

// sameCursorRows is whether two reads of issue_facts_cursor (cursors) hold the same rows: the same
// names, each at the same position and stamped at the same instant. It compares the stamps with
// time.Time.Equal and not ==, which also compares the Location and the monotonic reading, so two
// reads of one instant that a decoder placed in different locations would read as a move, and
// requireNotIdle would then pass a pass that wrote nothing.
func sameCursorRows(a, b map[string]cursor) bool {
	return maps.EqualFunc(a, b, func(x, y cursor) bool { return x.position == y.position && x.updatedAt.Equal(y.updatedAt) })
}

// TestAPassWithEveryFeedAtItsHeadReadsNoProject: a pass of a stamped build whose feeds all stand
// at their heads, whose workflow feed holds nothing, and whose registry and Legion settings stand
// where its last page read them, reads its head probes alone and writes nothing, its cursors'
// stamps included (requireIdle). Each thing an idle pass probes moves the next pass back to a
// page (requireNotIdle), which computes what moved, and the pass after that page is idle again:
//
//   - an observation of an open issue, which the next pass computes;
//   - a Legion setting that names a new project and moves no feed, whose project the next pass
//     reads whole;
//   - a process of another stamped build in the registry, a roll, during which no pass is idle,
//     and the end of the roll;
//   - a workflow write the workflow feed heard.
//
// A page's write appends the change rows of the stored rows it changed, which the pass after it
// reads (TestOnePassWritesEveryIssueWithPhaseWorkAndAdvancesEveryCursor), so that pass reads a page
// too before the feeds stand at their heads.
func TestAPassWithEveryFeedAtItsHeadReadsNoProject(t *testing.T) {
	t.Parallel()
	seeded := seed(t, 2)
	run := startConsumer(seeded, stampedTestBuild, seeded.now)
	if changed := run.pass(t); len(changed) == 0 {
		t.Fatalf("the whole read of %s changed no row", run.fixture.Project)
	}
	requireNotIdle(t, run, "the pass after the whole read, over the change rows its write appended")
	requireIdle(t, run, "after the whole read")

	open := run.fixture.Open[0]
	run.observe(t, open, legion.FieldPhase, legion.PhaseTesting, run.at.Add(30*time.Second))
	if changed := requireNotIdle(t, run, "after an observation"); !slices.Contains(changed, open) {
		t.Errorf("the pass after an observation of %s changed %v, which does not hold it", open, changed)
	}
	requireNotIdle(t, run, "the pass after the observation's, over the change rows its write appended")
	requireIdle(t, run, "after the observation")

	run.exec(t, "write a project", `insert into projects (key, name, default_assignee) values ('NEWLEGION', 'NEWLEGION', 'alice')`)
	run.exec(t, "name its Legion daemon", `
		insert into legion_settings (project, state_url, created_by, updated_at)
		values ('NEWLEGION', 'http://legion.invalid/state', '{"kind":"user","id":"alice"}'::jsonb, now())`)
	requireNotIdle(t, run, "after a Legion setting of a new project")
	var computed bool
	if err := run.database.Pool.QueryRow(t.Context(), `select exists (select from issue_facts_computed where project_key = 'NEWLEGION')`).Scan(&computed); err != nil || !computed {
		t.Errorf("the pass after NEWLEGION's setting recorded no whole read of it (%v), so the project's work was skipped", err)
	}
	requireIdle(t, run, "after the setting")

	unregister := register(t, run, previousRelease)
	requireNotIdle(t, run, "after a process of another stamped build registered")
	requireNotIdle(t, run, "during the roll")
	unregister()
	requireNotIdle(t, run, "after the other build's process left")
	requireIdle(t, run, "after the roll")

	run.deps.Workflow = &WorkflowSignals{keys: map[string]bool{}, wake: make(chan struct{}, 1)}
	requireIdle(t, run, "with a workflow feed that holds nothing")
	run.deps.Workflow.signalled(open)
	requireNotIdle(t, run, "after a workflow write")
	requireIdle(t, run, "after the workflow write")
}

// untilIdle runs traced passes a minute apart until one is idle, as requireIdle reads one, and
// fails the test unless one is within four: what a page owes after the one a probe brought back,
// the change rows its write appended among them, is read by then.
func untilIdle(t *testing.T, run *consumer, what string) {
	t.Helper()
	for range 4 {
		run.at = run.at.Add(time.Minute)
		before := run.cursors(t)
		statements, changed := tracedPass(t, run)
		if len(changed) == 0 && sameCursorRows(run.cursors(t), before) &&
			!slices.ContainsFunc(statements, func(statement timedStatement) bool { return idleReads.MatchString(statement.SQL) }) {
			return
		}
	}
	t.Fatalf("%s: no pass of four was idle", what)
}

// TestEachProbeOfAnIdlePassBringsBackAPage: each probe of an idle pass (idlePass) answers for a
// write that owes a page, so after each of these writes the next pass of a stamped build reads a
// page (requireNotIdle), and the passes after it are idle again (untilIdle):
//
//   - an event, which moves the events feed alone;
//   - an observation newer than the pass's moment, which the page holds, and the pass after it,
//     which still holds it, until the clock passes the observation;
//   - the change the change cursor rests on recorded again at another moment, as a reset of the
//     change log records its first change at a sequence a cursor can already stand at;
//   - a newer build's record of the project, dated ten minutes on, written with an observation:
//     every page in those ten minutes yields the project to that build, so every pass in them
//     reads a page because the page before it yielded, its feeds at their heads or not, and the
//     first page after them takes the project back;
//   - a later moment in the roll row, as another process's page writes it when it finds a roll;
//   - a change row waiting in the delivery outbox, which a pass that reads a page drains;
//   - a Legion setting moved from one project to another in one transaction, at the moment the
//     newest setting already held, so only the list of projects moved;
//   - the compare a new listener connection owes (WorkflowSignals.connected), with no key;
//   - the clock moved past half the change log's retention since a page last read the log to its
//     end, after which the change cursor would read lost (delivery.CursorLost) and every project
//     be read whole; the page the pass then reads stamps the cursor again.
func TestEachProbeOfAnIdlePassBringsBackAPage(t *testing.T) {
	t.Parallel()
	seeded := seed(t, 2)
	run := startConsumer(seeded, stampedTestBuild, seeded.now)
	project, open := run.fixture.Project, run.fixture.Open[0]
	run.exec(t, "write a project", `insert into projects (key, name, default_assignee) values ('NEWLEGION', 'NEWLEGION', 'alice'), ('NEWLEGION2', 'NEWLEGION2', 'alice')`)
	run.exec(t, "name its Legion daemon", `
		insert into legion_settings (project, state_url, created_by, updated_at)
		values ('NEWLEGION', 'http://legion.invalid/state', '{"kind":"user","id":"alice"}'::jsonb, now())`)
	run.pass(t)
	untilIdle(t, run, "after the whole read")

	run.writeEvent(t, open, "implementer", "issue.updated", `{"status":"in_progress"}`, run.at)
	requireNotIdle(t, run, "after an event")
	untilIdle(t, run, "after the event")

	run.observe(t, open, legion.FieldPhase, legion.PhaseReviewing, run.at.Add(time.Hour))
	// A pass that holds an observation says so (pass's held), which consumer.pass refuses, so these
	// two run the pass themselves: each must read a page, its cursor rows stamped, and hold the row.
	for _, what := range []string{"after an observation newer than the pass's moment", "while the observation is held"} {
		run.at = run.at.Add(time.Minute)
		before := run.cursors(t)
		if _, err := run.deps.Horizon.Await(t.Context()); err != nil {
			t.Fatalf("await the event log's safe horizon: %v", err)
		}
		if _, held, err := pass(t.Context(), run.deps, run.sched); err != nil || !held {
			t.Errorf("%s: the pass answered held=%t (%v), want a pass that holds the observation", what, held, err)
		}
		if sameCursorRows(run.cursors(t), before) {
			t.Errorf("%s: the pass left every cursor row as it stood, so it read no page", what)
		}
	}
	run.at = run.at.Add(2 * time.Hour)
	untilIdle(t, run, "after the clock passed the held observation")

	var changes int
	if err := run.database.Pool.QueryRow(t.Context(), `select count(*) from delivery_changes`).Scan(&changes); err != nil || changes == 0 {
		t.Fatalf("the delivery change log holds %d changes (%v), and the case needs the one the change cursor rests on", changes, err)
	}
	run.exec(t, "record the newest change again at another moment",
		`update delivery_changes set at = at + interval '1 second' where seq = (select max(seq) from delivery_changes)`)
	requireNotIdle(t, run, "after the change the change cursor rests on was recorded again")
	untilIdle(t, run, "after the change was recorded again")

	// The record is the newer build's, dated ten minutes on, so the registry cannot judge its build
	// for those ten minutes (registryLag) and every page in them yields the project: the passes in
	// them read a page each because the page before yielded, the change rows of the observation's
	// page read by the second of them. Once the clock passes the record's moment and its build
	// serves no process, a page takes the project back.
	yieldedUntil := run.at.Add(10 * time.Minute)
	run.exec(t, "record the project as a newer build's", `update issue_facts_computed set computed_build = $1, computed_at = $2 where project_key = $3`,
		newRelease, yieldedUntil, project)
	run.observe(t, open, legion.FieldPhase, legion.PhaseTesting, run.at)
	for _, what := range []string{"after a newer build recorded the project", "the pass after the page that yielded", "the second pass after a page that yielded",
		"the third pass after a page that yielded"} {
		requireNotIdle(t, run, what)
		if build, _ := markedBuild(t, run); build != newRelease {
			t.Fatalf("%s: the project's record names %q, and the newer build's record stands until %s", what, build, yieldedUntil)
		}
	}
	run.at = yieldedUntil.Add(time.Minute)
	untilIdle(t, run, "after the clock passed the newer build's record")
	if build, _ := markedBuild(t, run); build != stampedTestBuild {
		t.Errorf("after the clock passed the newer build's record, the project's record names %q, want this build's %q", build, stampedTestBuild)
	}

	if tag, err := run.database.Pool.Exec(t.Context(), `update issue_facts_cursor set at = $1 where name = $2`, run.at, rollCursor); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write a later moment into the roll row: %v, %d rows", err, tag.RowsAffected())
	}
	requireNotIdle(t, run, "after another process's page wrote a roll")
	untilIdle(t, run, "after the roll row moved")

	run.exec(t, "leave a change row in the delivery outbox", `insert into delivery_changes_pending (kind, repo, ref) values ('issue_facts', $1, $2)`, project, open)
	requireNotIdle(t, run, "with a change row waiting in the delivery outbox")
	var pending bool
	if err := run.database.Pool.QueryRow(t.Context(), `select exists (select from delivery_changes_pending)`).Scan(&pending); err != nil || pending {
		t.Errorf("the pass that read a page left the delivery outbox holding a change (%v)", err)
	}
	untilIdle(t, run, "after the outbox drained")

	run.exec(t, "move the Legion setting to another project at the newest moment", `
		with gone as (delete from legion_settings where project = 'NEWLEGION' returning state_url, created_by, updated_at)
		insert into legion_settings (project, state_url, created_by, updated_at)
		select 'NEWLEGION2', state_url, created_by, (select max(updated_at) from legion_settings) from gone`)
	requireNotIdle(t, run, "after a Legion setting moved to another project")
	untilIdle(t, run, "after the setting moved")

	run.deps.Workflow = &WorkflowSignals{keys: map[string]bool{}, wake: make(chan struct{}, 1)}
	run.deps.Workflow.connected()
	requireNotIdle(t, run, "with the compare a new listener connection owes")
	untilIdle(t, run, "after the compare")

	run.at = run.at.Add(delivery.ChangeRetention/2 + time.Minute)
	requireNotIdle(t, run, "after half the change log's retention passed since a page read it to its end")
	if stamped := run.cursors(t)[changesCursor].updatedAt; run.at.Sub(stamped) > delivery.ChangeRetention/2 {
		t.Errorf("the pass left the change cursor's read of the log to its end at %s, %s before its own moment, over half the retention",
			stamped.UTC(), run.at.Sub(stamped))
	}
	untilIdle(t, run, "after the change cursor was stamped again")
}

// TestAnIdlePassOfAnotherProcessLeavesTheHoldersInputsWarm: two processes of one release share the
// lease, and both are woken by each commit, so the one that found the lease held passes after the
// other's passes have read the commit and the change rows its write appended. That pass is idle and
// writes no cursor row, so the process that read the commit still finds the cursor rows its own
// page wrote (keptInputs.judge), and its next computation of the tree it read holds the tree's
// inputs: it sends no read of the tree's whole observations. A pass that stamped its cursors there
// would make the other process forget every input and read the tree cold. Where the other process
// runs the pass over the change rows instead, it reads a page and the holder reads cold after it
// (pass's doc).
func TestAnIdlePassOfAnotherProcessLeavesTheHoldersInputsWarm(t *testing.T) {
	seeded := seed(t, 2)
	holder := startConsumer(seeded, stampedTestBuild, seeded.now)
	holder.pass(t)
	holder.pass(t)
	other := startConsumer(seeded, stampedTestBuild, seeded.now)
	other.pass(t)

	open := seeded.fixture.Open[0]
	holder.at = holder.at.Add(time.Minute)
	holder.observe(t, open, legion.FieldPhase, legion.PhaseTesting, holder.at.Add(-time.Second))
	if changed := holder.pass(t); !slices.Contains(changed, open) {
		t.Fatalf("the holder's pass after an observation of %s changed %v, which does not hold it", open, changed)
	}
	holder.pass(t)
	other.at = holder.at
	requireIdle(t, other, "the other process, woken by the holder's commits")

	holder.at = holder.at.Add(time.Minute)
	holder.observe(t, open, legion.FieldPhase, legion.PhaseReviewing, holder.at.Add(-time.Second))
	statements, changed := tracedPass(t, holder)
	if !slices.Contains(changed, open) {
		t.Fatalf("the holder's pass after a second observation of %s changed %v, which does not hold it", open, changed)
	}
	for _, statement := range statements {
		if keyedReads[0].is(compactSQL(statement.SQL)) {
			t.Errorf("the holder read the whole observations of %v after the other process's idle pass, so it held no input of the tree it read: %s",
				scopeKeys(t, keyedReads[0].name, statement), compactSQL(statement.SQL))
		}
	}
}
