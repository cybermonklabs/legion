package telemetry_test

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// unknownHole is the history load's row of an unknown interval of project TL, 10:40 to 11:00 on
// 2026-12-11, inside TL-2's first implementing phase, as the load writes it (deployment fill, no
// issue, the event's keys in Postgres jsonb's order).
const unknownHole = "INSERT INTO events.legion_state_events (deployment, project, state_id, run, seq, first_seq, last_seq, at, more, kind, issue_key, event, project_key, written_at) " +
	"VALUES ('fill', 'TL', 'observations', 'hole', 7, 7, 7, '2026-12-11 10:40:00.000', 0, 'unknown', '', " +
	`'{"seq": 7, "from": "2026-12-11T10:40:00+00:00", "kind": "unknown", "cause": "hole", "until": "2026-12-11T11:00:00+00:00", "reason": "gap"}', 'TL', now64(3, 'UTC'))`

const (
	// unknownSegmentsQuery is TL-2's segments from 10:30 to 11:30 in a view of the timeline's columns.
	unknownSegmentsQuery = "SELECT formatDateTime(from_at, '%H:%i'), formatDateTime(to_at, '%H:%i'), kind, segment, state, detail " +
		"FROM %s WHERE project = 'TL' AND issue_key = 'TL-2' AND from_at >= '2026-12-11 10:30:00' AND to_at <= '2026-12-11 11:30:00' ORDER BY from_at"
	// unknownClaim is the text of events.issue_intervals' claim of an unknown interval, which the
	// controls change.
	unknownClaim = "CAST((h.1, h.2, 0, 'unknown'"
)

// issueReads answers one issue's state spans, stage visits and segments, each as its rows.
func issueReads(t *testing.T, store *telemetrytest.Store, issue string) (spans, visits, segments string) {
	t.Helper()
	spans = timelineRows(t, store, "SELECT field, role, step, value, started_at, ended_at FROM events.issue_state_spans "+
		"WHERE project = 'TL' AND issue_key = '"+issue+"' ORDER BY field, role, step, started_at, value")
	return spans, timelineRows(t, store, on(visitsQuery, issue)), timelineRows(t, store, on(intervalsQuery, issue))
}

// TestTheTimelineReadsTheHistoryLoadsUnknownIntervals: an unknown interval the history load writes
// for TL's daemon (a hole, 10:40 to 11:00, inside TL-2's first implementing phase) leaves TL-2's
// state spans and stage visits as they were, and the live and the stored timeline give the hole as
// an `unknown` segment ahead of the implementer's visit, which reads on either side of it as before;
// the insert of the row alone makes the stored timeline compute TL-2 again. Controls: with no
// events.timeline_changes_unknown_mv the stored timeline keeps TL-2's segments as they were, and
// events.issue_intervals as 20261222150106_design_gate_stepless makes it reads the hole as the work.
func TestTheTimelineReadsTheHistoryLoadsUnknownIntervals(t *testing.T) {
	store := fixtureStore(t)
	admin := store.Client(telemetrytest.Admin)
	stored := strings.Replace(unknownSegmentsQuery, "%s", "events.issue_timeline", 1)
	live := strings.Replace(unknownSegmentsQuery, "%s", "events.issue_intervals", 1)
	// The fixture's rows are stored. Its old marks must not hide a broken feed.
	if err := admin.Exec(t.Context(), "TRUNCATE TABLE events.timeline_changes SYNC"); err != nil {
		t.Fatalf("clear old timeline changes: %v", err)
	}
	if old := count(t, store, "SELECT count() FROM events.timeline_changes"); old != 0 {
		t.Fatalf("timeline change feed still has %d old marks before the unknown interval", old)
	}
	before := timelineRows(t, store, stored)
	const beforeHole = "10:32\t11:20\tstage\timplementer\tworking\t1"
	if !strings.Contains(before, beforeHole) {
		t.Fatalf("stored seed lacks TL-2's pre-hole working segment: %q", before)
	}
	spansBefore, visitsBefore, _ := issueReads(t, store, "TL-2")

	// Control: with no feed of the row's issues, the insert leaves the stored timeline as it was.
	restoreFeed := changedFeed(t, store, "timeline_changes_unknown_mv")
	if err := admin.Exec(t.Context(), unknownHole); err != nil {
		t.Fatal(err)
	}
	refreshTimeline(t, store)
	if got := timelineRows(t, store, stored); got != before {
		t.Fatalf("control: with no events.timeline_changes_unknown_mv the stored timeline of TL-2 changed:\n got %s\nwant %s", got, before)
	}
	restoreFeed()

	if spans, visits, _ := issueReads(t, store, "TL-2"); spans != spansBefore || visits != visitsBefore {
		t.Errorf("TL-2's state spans or stage visits changed with the interval:\nspans %s\nwant  %s\nvisits %s\nwant   %s", spans, spansBefore, visits, visitsBefore)
	}
	wantSegments := strings.Join([]string{
		"10:30\t10:32\tstage\timplementer\tqueued\t1",
		"10:32\t10:40\tstage\timplementer\tworking\t1",
		"10:40\t11:00\tunknown\tunknown\t\thole",
		"11:00\t11:20\tstage\timplementer\tworking\t1",
		"11:20\t11:30\tstage\timplementer\tidle\t1",
	}, "\n")
	if got := timelineRows(t, store, live); got != wantSegments {
		t.Errorf("events.issue_intervals of TL-2:\n got %s\nwant %s", got, wantSegments)
	}

	// The row's insert, with the feed, marks TL-2 changed, so a refresh stores the same segments.
	if err := admin.Exec(t.Context(), unknownHole); err != nil {
		t.Fatal(err)
	}
	refreshTimeline(t, store)
	if got := timelineRows(t, store, stored); got != wantSegments {
		t.Errorf("events.issue_timeline of TL-2 after the refresh:\n got %s\nwant %s", got, wantSegments)
	}

	// Control: events.issue_intervals as the migration before this one makes it reads through the hole.
	schema := store.Client(telemetrytest.Schema)
	if err := schema.Exec(t.Context(), statementIn(t, "20261222150106_design_gate_stepless.up.sql", "CREATE OR REPLACE VIEW events.issue_intervals\n")); err != nil {
		t.Fatal(err)
	}
	if got := timelineRows(t, store, live); strings.Contains(got, "unknown") || !strings.Contains(got, beforeHole) {
		t.Errorf("control: events.issue_intervals as 20261222150106 makes it does not read the hole as the implementer's work:\n%s", got)
	}
	if err := schema.Exec(t.Context(), timelineStatement(t, "CREATE OR REPLACE VIEW events.issue_intervals\n")); err != nil {
		t.Fatal(err)
	}
}

// TestAnUnknownIntervalChangesOnlyTheTimeItCovers (Review11943's first case): TL-9's implementing
// phase runs 10:00 to 12:00 on 2026-12-13 with no slot (its slot change is null) and ends at done; an
// unknown interval of TL on the next day, 10:40 to 11:00, covers none of TL-9's open time. TL-9's
// state spans, its visit (the implementer 10:00 to 12:00) and its segments read as before the
// interval's row. Control: an unknown claim that reaches back before its interval's start reads
// TL-9's two hours as unknown.
func TestAnUnknownIntervalChangesOnlyTheTimeItCovers(t *testing.T) {
	store := fixtureStore(t)
	f := newTimelineFixture(t)
	f.event, f.seq, f.outbox = 90000, 900, 900
	filed := "2026-12-13T10:00:00Z"
	f.issue("TL-9", "issue.created", filed, filed, "todo", []string{"type:proof"}, []string{}, "")
	f.state("TL-9", filed, change("phase", nil, "implementing"), change("slot", nil, nil))
	f.state("TL-9", "2026-12-13T12:00:00Z", change("phase", "implementing", "done"))
	f.issue("TL-9", "issue.closed", "2026-12-13T12:00:00Z", filed, "done", []string{"type:proof"}, []string{}, "")
	f.send(store)

	spansBefore, visitsBefore, segmentsBefore := issueReads(t, store, "TL-9")
	if !strings.HasPrefix(visitsBefore, "implementer\t1\t10:00\tphase\t12:00\tphase\t120") {
		t.Fatalf("events.stage_visits of TL-9 with no interval: %s", visitsBefore)
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), strings.ReplaceAll(unknownHole, "2026-12-11", "2026-12-14")); err != nil {
		t.Fatal(err)
	}
	spans, visits, segments := issueReads(t, store, "TL-9")
	if spans != spansBefore {
		t.Errorf("events.issue_state_spans of TL-9 changed with the interval:\n got %s\nwant %s", spans, spansBefore)
	}
	if visits != visitsBefore {
		t.Errorf("events.stage_visits of TL-9 changed with the interval:\n got %s\nwant %s", visits, visitsBefore)
	}
	if segments != segmentsBefore {
		t.Errorf("events.issue_intervals of TL-9 changed with the interval:\n got %s\nwant %s", segments, segmentsBefore)
	}

	restore := changedView(t, store, "issue_intervals", unknownClaim, "CAST((toDateTime64(0, 3, 'UTC'), h.2, 0, 'unknown'")
	if got := timelineRows(t, store, on(intervalsQuery, "TL-9")); got == segmentsBefore || !strings.Contains(got, "\tunknown\tunknown\t") {
		t.Errorf("control: an unknown claim from before its interval still gives TL-9's segments:\n%s", got)
	}
	restore()
}

// TestAStageVisitAcrossAnIntervalReadsUnknownForTheTimeItCoversAlone (Review11943's delta case):
// TL-10's implementing phase runs 10:00 to 12:00 on 2026-12-15; its slot is null at 10:00, held from
// 10:40 and null again from 11:00, so its first 40 minutes are a wait for a slot and its visit runs
// from 10:40 to 12:00. An unknown interval of TL from 10:40 to 11:00 leaves its state spans and its
// visit as they were; its segments are the same wait to 10:40, `unknown` to 11:00 and the
// implementer's visit to 12:00. Control: the unknown claim ranked where the state lane's first claim
// ranks (3), below a stage visit, leaves the visit's time inside the interval as the stage.
func TestAStageVisitAcrossAnIntervalReadsUnknownForTheTimeItCoversAlone(t *testing.T) {
	store := fixtureStore(t)
	f := newTimelineFixture(t)
	f.event, f.seq, f.outbox = 91000, 950, 950
	d := func(hm string) string { return "2026-12-15T" + hm + ":00Z" }
	f.issue("TL-10", "issue.created", d("10:00"), d("10:00"), "todo", []string{"type:proof"}, []string{}, "")
	f.state("TL-10", d("10:00"), change("phase", nil, "implementing"), change("slot", nil, nil))
	f.state("TL-10", d("10:40"), change("slot", nil, 0))
	f.state("TL-10", d("11:00"), change("slot", 0, nil))
	f.state("TL-10", d("12:00"), change("phase", "implementing", "done"))
	f.issue("TL-10", "issue.closed", d("12:00"), d("10:00"), "done", []string{"type:proof"}, []string{}, "")
	f.send(store)

	segments := "SELECT formatDateTime(from_at, '%H:%i'), formatDateTime(to_at, '%H:%i'), kind, segment, detail " +
		"FROM events.issue_intervals WHERE project = 'TL' AND issue_key = 'TL-10' ORDER BY position"
	spansBefore, visitsBefore, _ := issueReads(t, store, "TL-10")
	if got, want := timelineRows(t, store, segments), "10:00\t10:40\twait\tslot\timplementer\n10:40\t12:00\tstage\timplementer\t1"; got != want {
		t.Fatalf("events.issue_intervals of TL-10 with no interval:\n got %s\nwant %s", got, want)
	}

	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), strings.ReplaceAll(unknownHole, "2026-12-11", "2026-12-15")); err != nil {
		t.Fatal(err)
	}
	if spans, visits, _ := issueReads(t, store, "TL-10"); spans != spansBefore || visits != visitsBefore {
		t.Errorf("TL-10's state spans or stage visits changed with the interval:\nspans %s\nwant  %s\nvisits %s\nwant   %s", spans, spansBefore, visits, visitsBefore)
	}
	want := strings.Join([]string{"10:00\t10:40\twait\tslot\timplementer", "10:40\t11:00\tunknown\tunknown\thole", "11:00\t12:00\tstage\timplementer\t1"}, "\n")
	if got := timelineRows(t, store, segments); got != want {
		t.Errorf("events.issue_intervals of TL-10 with the interval:\n got %s\nwant %s", got, want)
	}

	restore := changedView(t, store, "issue_intervals", unknownClaim, "CAST((h.1, h.2, 3, 'unknown'")
	if got := timelineRows(t, store, segments); strings.Contains(got, "10:40\t11:00\tunknown") {
		t.Errorf("control: an unknown claim below a stage visit still reads TL-10's visit inside the interval as unknown:\n%s", got)
	}
	restore()
}

// unknownVersion is this migration's version: a store of the release before it holds the history
// load's unknown rows and no table of their intervals.
const unknownVersion = 20261222150227

// TestTheMigrationMarksTheIssuesOfTheUnknownRowsStoredBeforeIt: on a store of the release before
// this migration, the history load wrote TL's hole (10:40 to 11:00 inside TL-2's first implementing
// phase) and the refresh stored TL-2's timeline without it; the migration copies the interval and
// marks TL's issues changed, so one refresh stores TL-2's `unknown` segment. Control: the
// migration's statements but the marks, as aa6c87e5 wrote it, copy the interval and leave the stored
// timeline as it was after a refresh, though the live view gives the interval.
func unknownMigrationCase(t *testing.T, hold func(*testing.T, *telemetrytest.Store), send func(*testing.T, *telemetrytest.Store, *timelineFixture), settle func(*testing.T, *telemetrytest.Store)) {
	store := telemetrytest.Start(t, telemetrytest.EnvOptions())
	schema := store.Client(telemetrytest.Schema)
	if _, err := telemetry.MigrateBefore(t.Context(), schema, unknownVersion); err != nil {
		t.Fatalf("apply the migrations before %d: %v", unknownVersion, err)
	}
	store.StartReader(t)
	hold(t, store)
	send(t, store, timelineIssues(t))
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), unknownHole); err != nil {
		t.Fatal(err)
	}
	settle(t, store)
	stored := strings.Replace(unknownSegmentsQuery, "%s", "events.issue_timeline", 1)
	live := strings.Replace(unknownSegmentsQuery, "%s", "events.issue_intervals", 1)
	wantBefore := strings.Join([]string{
		"10:30\t10:32\tstage\timplementer\tqueued\t1",
		"10:32\t11:20\tstage\timplementer\tworking\t1",
		"11:20\t11:30\tstage\timplementer\tidle\t1",
	}, "\n")
	if got := store.Query(t, telemetrytest.Admin, stored); got != wantBefore {
		t.Fatalf("the stored timeline of TL-2 on the release before the migration:\n got %s\nwant %s", got, wantBefore)
	}
	wantSegments := strings.Join([]string{
		"10:30\t10:32\tstage\timplementer\tqueued\t1",
		"10:32\t10:40\tstage\timplementer\tworking\t1",
		"10:40\t11:00\tunknown\tunknown\t\thole",
		"11:00\t11:20\tstage\timplementer\tworking\t1",
		"11:20\t11:30\tstage\timplementer\tidle\t1",
	}, "\n")

	// Control: the migration with no marks.
	statements, err := telemetry.Statements(statementFile(t, unknownVersion))
	if err != nil {
		t.Fatal(err)
	}
	marks := 0
	for _, statement := range statements {
		if strings.Contains(statement, "INSERT INTO events.timeline_changes") {
			marks++
			continue
		}
		if err := schema.Exec(t.Context(), statement); err != nil {
			t.Fatalf("control: %s: %v", statement, err)
		}
	}
	if marks != 1 {
		t.Fatalf("control: the migration holds %d statements that mark issues changed, want 1", marks)
	}
	if got := store.Query(t, telemetrytest.Admin, live); got != wantSegments {
		t.Fatalf("control: the live timeline of TL-2 after the copy:\n got %s\nwant %s", got, wantSegments)
	}
	refreshTimeline(t, store)
	if got := store.Query(t, telemetrytest.Admin, stored); got != wantBefore {
		t.Errorf("control: with no marks, the stored timeline of TL-2 changed after a refresh:\n got %s\nwant %s", got, wantBefore)
	}

	// The migration as the runner applies it, every statement of it again, the marks among them.
	if _, err := telemetry.Migrate(t.Context(), schema, func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }); err != nil {
		t.Fatalf("apply the migration %d: %v", unknownVersion, err)
	}
	refreshTimeline(t, store)
	if got := store.Query(t, telemetrytest.Admin, stored); got != wantSegments {
		t.Errorf("the stored timeline of TL-2 after the migration and one refresh:\n got %s\nwant %s", got, wantSegments)
	}
}

// statementFile is the text of the migration of version.
func statementFile(t *testing.T, version int) string {
	t.Helper()
	files, err := telemetry.SchemaFiles.ReadDir("schema")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasPrefix(file.Name(), strconv.Itoa(version)+"_") {
			text, err := telemetry.SchemaFiles.ReadFile("schema/" + file.Name())
			if err != nil {
				t.Fatal(err)
			}
			return string(text)
		}
	}
	t.Fatalf("no migration of version %d", version)
	return ""
}

// statementIn is the statement that holds start in the migration file name.
func statementIn(t *testing.T, name, start string) string {
	t.Helper()
	text, err := telemetry.SchemaFiles.ReadFile("schema/" + name)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := telemetry.Statements(string(text))
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range statements {
		if strings.Contains(statement, start) {
			return statement
		}
	}
	t.Fatalf("%s holds no statement %q", name, start)
	return ""
}

func scratchWhole(t *testing.T, store *telemetrytest.Store, f *timelineFixture) { f.send(store) }

func scratchMove(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	backdateTimelineChanges(t, store)
	refreshUntilStored(t, store)
}

func scratchHoldNoWait(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	for _, view := range []string{timelineRefresh, timelineReconcile, ciRefresh, ciDue, segmentsRefresh} {
		if count(t, store, "SELECT count() FROM system.tables WHERE database = 'events' AND name = '"+view+"'") == 0 {
			continue
		}
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "ALTER TABLE events."+view+" MODIFY REFRESH EVERY 1 YEAR APPEND"); err != nil {
			t.Fatalf("hold events.%s's schedule: %v", view, err)
		}
	}
}

const scratchStatus = "SELECT status FROM system.view_refreshes WHERE database = 'events' AND view = '" + timelineRefresh + "'"

// scratchLateRefresh makes the view again, so that ClickHouse starts its first refresh at once, and
// makes each refresh sleep 4 s after it has taken its snapshot of the changes. It then asks for a second
// refresh, which ClickHouse queues behind the first and which takes its own snapshot when it starts.
func scratchLateRefresh(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	schema := store.Client(telemetrytest.Schema)
	statement := timelineStatement(t, "CREATE MATERIALIZED VIEW IF NOT EXISTS events."+timelineRefresh+"\n")
	const mark = "(SELECT max(through) FROM events.issue_timeline_rows) AS mark"
	if strings.Count(statement, mark) != 1 {
		t.Fatalf("the refresh's statement holds %d marks", strings.Count(statement, mark))
	}
	late := strings.Replace(statement, mark, "(SELECT max(through) FROM events.issue_timeline_rows WHERE (SELECT sum(slept) FROM (SELECT sleepEachRow(1) AS slept FROM numbers(4) SETTINGS max_block_size = 1)) = 0) AS mark", 1)
	for _, statement := range []string{"DROP VIEW events." + timelineRefresh + " SYNC", late} {
		if err := schema.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	testwait.Until(t, "the late refresh to run", func() (string, bool) {
		got := store.Query(t, telemetrytest.Admin, scratchStatus)
		return got, got == "Running"
	})
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM REFRESH VIEW events."+timelineRefresh); err != nil {
		t.Fatal(err)
	}
	t.Logf("FORCED before the hold: %s, and a second refresh is queued", store.Query(t, telemetrytest.Admin, scratchStatus))
}

// scratchSplit sends the fixture up to its first message on TL-2, lets a refresh that still runs
// end, and sends the rest.
func scratchSplit(t *testing.T, store *telemetrytest.Store, f *timelineFixture) {
	t.Helper()
	cut := slices.IndexFunc(f.publish, func(p telemetrytest.Publish) bool {
		return bytes.Contains(p.Event, []byte("TL-2")) || bytes.Contains(p.Payload, []byte("TL-2")) || bytes.Contains(p.Body, []byte("TL-2"))
	})
	if cut < 1 {
		t.Fatalf("the fixture's first message on TL-2 is number %d", cut)
	}
	rest := f.publish[cut:]
	f.publish = f.publish[:cut]
	f.send(store)
	t.Logf("FORCED the first %d of %d messages are stored; the refresh is %s", cut, cut+len(rest), store.Query(t, telemetrytest.Admin, scratchStatus))
	if strings.Contains(t.Name(), "NewYear") {
		scratchNewYear(t, store)
	}
	testwait.Until(t, "the late refresh to end", func() (string, bool) {
		got := store.Query(t, telemetrytest.Admin, scratchStatus)
		return got, got != "Running" && got != "Scheduling"
	})
	rows := store.Query(t, telemetrytest.Admin, "SELECT count(), max(through) FROM events.issue_timeline_rows")
	t.Logf("FORCED before the rest: %s", rows)
	if (strings.Contains(t.Name(), "WithNoWait") || strings.Contains(t.Name(), "NewYearEvery")) && strings.HasPrefix(rows, "0\t") {
		t.Fatal("FORCED the refresh stored nothing: the order was not made")
	}
	f.publish = rest
	f.send(store)
	t.Logf("FORCED the oldest change of TL-2: %s", store.Query(t, telemetrytest.Admin, "SELECT min(changed_at) FROM events.timeline_changes WHERE issue_key = 'TL-2'"))
}

func TestTheMigrationMarksTheIssuesOfTheUnknownRowsStoredBeforeIt(t *testing.T) {
	unknownMigrationCase(t, holdTimelineRefreshes, scratchWhole, scratchMove)
}

func TestScratchTodaysWait(t *testing.T) {
	unknownMigrationCase(t, scratchHoldNoWait, scratchWhole, settleTimeline)
}

func TestScratchLateRefreshWithTheWait(t *testing.T) {
	unknownMigrationCase(t, func(t *testing.T, store *telemetrytest.Store) {
		scratchLateRefresh(t, store)
		holdTimelineRefreshes(t, store)
	}, scratchSplit, scratchMove)
}

func TestScratchLateRefreshWithNoWait(t *testing.T) {
	unknownMigrationCase(t, func(t *testing.T, store *telemetrytest.Store) {
		scratchLateRefresh(t, store)
		scratchHoldNoWait(t, store)
	}, scratchSplit, scratchMove)
}

func TestScratchPlantedNoRefresh(t *testing.T) {
	unknownMigrationCase(t, holdTimelineRefreshes, scratchWhole, backdateTimelineChanges)
}

func TestScratchPlantedOldChange(t *testing.T) {
	unknownMigrationCase(t, holdTimelineRefreshes, scratchWhole, func(t *testing.T, store *telemetrytest.Store) {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.timeline_changes (changed_at, project, issue_key) VALUES (now64(3, 'UTC') - INTERVAL 2 HOUR, 'TL', 'TL-2')"); err != nil {
			t.Fatal(err)
		}
		scratchMove(t, store)
	})
}

// scratchNewYear sets the clock of the timeline's refresh to 5 s after midnight on 1 January, waits
// until the view has its next refresh later than that, and gives it the server's clock again.
func scratchNewYear(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	const next = "SELECT status, next_refresh_time FROM system.view_refreshes WHERE database = 'events' AND view = '" + timelineRefresh + "'"
	t.Logf("FORCED before New Year: %s", store.Query(t, telemetrytest.Admin, next))
	if err := admin.Exec(t.Context(), "SYSTEM TEST VIEW events."+timelineRefresh+" SET FAKE TIME '2027-01-01 00:00:05'"); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the view's next refresh after New Year", func() (string, bool) {
		got := store.Query(t, telemetrytest.Admin, "SELECT status = 'Scheduled' AND next_refresh_time > toDateTime('2027-01-02 00:00:00') FROM system.view_refreshes WHERE database = 'events' AND view = '"+timelineRefresh+"'")
		return got, got == "1"
	})
	time.Sleep(3 * time.Second)
	t.Logf("FORCED after New Year: %s", store.Query(t, telemetrytest.Admin, next))
	if err := admin.Exec(t.Context(), "SYSTEM TEST VIEW events."+timelineRefresh+" UNSET FAKE TIME"); err != nil {
		t.Fatal(err)
	}
}

func scratchHoldEveryAndWait(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	scratchHoldNoWait(t, store)
	for _, view := range []string{timelineRefresh, timelineReconcile} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM WAIT VIEW events."+view); err != nil {
			t.Fatal(err)
		}
	}
}

func TestScratchNewYearEvery(t *testing.T) {
	unknownMigrationCase(t, scratchHoldEveryAndWait, scratchSplit, scratchMove)
}

func TestScratchNewYearHeld(t *testing.T) {
	unknownMigrationCase(t, holdTimelineRefreshes, scratchSplit, scratchMove)
}

// TestScratchScheduleBack holds the timeline's refresh in each of three ways, refreshes it on request,
// gives it its own 30-second schedule back and reads how long the next refresh takes to end. It starts
// just after a slot of that schedule, so a refresh that waits for the next slot waits most of 30 s.
func TestScratchScheduleBack(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	const last = "SELECT toUnixTimestamp(last_success_time) FROM system.view_refreshes WHERE database = 'events' AND view = '" + timelineRefresh + "'"
	for _, hold := range []string{"EVERY 1 YEAR", "EVERY 50 YEAR", "AFTER 1 YEAR"} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "ALTER TABLE events."+timelineRefresh+" MODIFY REFRESH "+hold+" APPEND"); err != nil {
			t.Fatal(err)
		}
		if hold != "EVERY 50 YEAR" {
			testwait.Until(t, "the start of a 30-second slot", func() (string, bool) {
				at := time.Now().Unix() % 30
				return fmt.Sprint(at), at < 3
			})
		}
		refreshTimeline(t, store)
		before := store.Query(t, telemetrytest.Admin, last)
		time.Sleep(1100 * time.Millisecond)
		scheduleTimelineRefresh(t, store)
		start := time.Now()
		testwait.Until(t, "the scheduled refresh to end", func() (string, bool) {
			got := store.Query(t, telemetrytest.Admin, last)
			return got, got != before
		})
		t.Logf("FORCED held with %s: the refresh of the real schedule ended after %s", hold, time.Since(start).Round(10*time.Millisecond))
	}
}

// scratchFailedRefresh applies the migration of the check attempts up to the statement that widens the
// stored visits, lets the refresh use up its three attempts there, and applies the other statements. It
// starts just after a slot of the 30-second schedule, so no scheduled refresh runs before the hold.
func scratchFailedRefresh(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	if _, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), checkAttemptsVersion); err != nil {
		t.Fatal(err)
	}
	schema, admin := store.Client(telemetrytest.Schema), store.Client(telemetrytest.Admin)
	statements, err := telemetry.Statements(statementFile(t, checkAttemptsVersion))
	if err != nil {
		t.Fatal(err)
	}
	cut := slices.IndexFunc(statements, func(statement string) bool { return strings.Contains(statement, "MODIFY COLUMN visits") }) + 1
	if cut < 1 || !strings.Contains(statements[cut], "VIEW events.stage_visits") {
		t.Fatalf("statement %d of the migration is not followed by the view's replacement", cut)
	}
	run := func(statements []string) {
		for _, statement := range statements {
			if err := schema.Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
		}
	}
	testwait.Until(t, "the start of a 30-second slot", func() (string, bool) {
		at := time.Now().Unix() % 30
		return fmt.Sprint(at), at >= 2 && at < 5
	})
	run(statements[:cut])
	if err := admin.Exec(t.Context(), "SYSTEM REFRESH VIEW events."+timelineRefresh); err != nil {
		t.Fatal(err)
	}
	const state = "SELECT status, exception LIKE '%TYPE_MISMATCH%', next_refresh_time > now() + 2, now(), next_refresh_time FROM system.view_refreshes WHERE database = 'events' AND view = '" + timelineRefresh + "'"
	testwait.Until(t, "the refresh to fail in the window and use up its attempts", func() (string, bool) {
		got := store.Query(t, telemetrytest.Admin, state)
		return got, strings.HasPrefix(got, "Scheduled\t1\t1\t")
	})
	t.Logf("FORCED in the window: %s", store.Query(t, telemetrytest.Admin, state))
	run(statements[cut:])
	t.Logf("FORCED after the migration's last statement: %s", store.Query(t, telemetrytest.Admin, state))
	return store
}

func TestScratchFailedRefreshOldHold(t *testing.T) {
	store := scratchFailedRefresh(t)
	scratchHoldNoWait(t, store)
	refreshTimeline(t, store)
	t.Log("FORCED the hold passed and the same refresh now succeeds")
}

func TestScratchFailedRefreshNewHold(t *testing.T) {
	store := scratchFailedRefresh(t)
	holdTimelineRefreshes(t, store)
	refreshTimeline(t, store)
	t.Log("FORCED the hold passed and the same refresh now succeeds")
}
