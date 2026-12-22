package telemetry_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// unknownHole is the history load's row of an unknown interval of project TL, 10:40 to 11:00 on
// 2026-12-11, inside TL-2's first implementing phase, as the load writes it (deployment fill, no
// issue, the event's keys in Postgres jsonb's order).
const unknownHole = "INSERT INTO events.legion_state_events (deployment, project, state_id, run, seq, first_seq, last_seq, at, more, kind, issue_key, event, project_key, written_at) " +
	"VALUES ('fill', 'TL', 'observations', 'hole', 7, 7, 7, '2026-12-11 10:40:00.000', 0, 'unknown', '', " +
	`'{"seq": 7, "from": "2026-12-11T10:40:00+00:00", "kind": "unknown", "cause": "hole", "until": "2026-12-11T11:00:00+00:00", "reason": "gap"}', 'TL', now64(3, 'UTC'))`

const (
	// unknownSpansQuery is TL-2's state spans that meet 10:30 to 11:30.
	unknownSpansQuery = "SELECT field, role, value, formatDateTime(started_at, '%H:%i'), ifNull(formatDateTime(ended_at, '%H:%i'), '-') " +
		"FROM events.issue_state_spans WHERE project = 'TL' AND issue_key = 'TL-2' AND started_at < '2026-12-11 11:30:00' " +
		"AND ifNull(ended_at, toDateTime64('2200-01-01 00:00:00', 3, 'UTC')) > '2026-12-11 10:30:00' ORDER BY field, role, started_at"
	// unknownSegmentsQuery is TL-2's segments from 10:30 to 11:30 in a view of the timeline's columns.
	unknownSegmentsQuery = "SELECT formatDateTime(from_at, '%H:%i'), formatDateTime(to_at, '%H:%i'), kind, segment, state, detail " +
		"FROM %s WHERE project = 'TL' AND issue_key = 'TL-2' AND from_at >= '2026-12-11 10:30:00' AND to_at <= '2026-12-11 11:30:00' ORDER BY from_at"
)

// TestTheTimelineReadsTheHistoryLoadsUnknownIntervals: an unknown interval the history load writes
// for TL's daemon (a hole, 10:40 to 11:00, inside TL-2's first implementing phase) cuts each of TL-2's
// state spans that meets it, the part inside reading `unknown` (the phase's with no role, each
// claim's with its role, the none spans' too; the held slot's part `none`); the live and the stored
// timeline give the interval as an `unknown` segment, the implementer's visit is two visits around
// it, and the insert of the row alone makes the stored timeline compute TL-2 again. Controls: the two
// views as 20261222061856_design_gate_stepless makes them read the hole as the state before it, and
// without events.timeline_changes_unknown_mv the stored timeline keeps TL-2's segments as they were.
func TestTheTimelineReadsTheHistoryLoadsUnknownIntervals(t *testing.T) {
	store := fixtureStore(t)
	admin := store.Client(telemetrytest.Admin)
	stored := strings.Replace(unknownSegmentsQuery, "%s", "events.issue_timeline", 1)
	live := strings.Replace(unknownSegmentsQuery, "%s", "events.issue_intervals", 1)
	// Every fixture change past the refresh's margin and stored, so a later refresh computes only
	// what a later change marks.
	settleTimeline(t, store)
	before := timelineRows(t, store, stored)

	// Control: with no feed of the row's issues, the insert leaves the stored timeline as it was.
	restoreFeed := changedFeed(t, store, "timeline_changes_unknown_mv")
	if err := admin.Exec(t.Context(), unknownHole); err != nil {
		t.Fatal(err)
	}
	settleTimeline(t, store)
	if got := timelineRows(t, store, stored); got != before {
		t.Fatalf("control: with no events.timeline_changes_unknown_mv the stored timeline of TL-2 changed:\n got %s\nwant %s", got, before)
	}
	restoreFeed()

	wantSpans := strings.Join([]string{
		"claim\tarchitect\tunknown\t10:40\t11:00",
		"claim\timplementer\tqueued\t10:30\t10:32",
		"claim\timplementer\tworking\t10:32\t10:40",
		"claim\timplementer\tunknown\t10:40\t11:00",
		"claim\timplementer\tworking\t11:00\t11:20",
		"claim\timplementer\tidle\t11:20\t11:30",
		"claim\tplanner\tunknown\t10:40\t11:00",
		"phase\t\tunknown\t10:40\t11:00",
		"phase\timplementer\timplementing\t10:30\t10:40",
		"phase\timplementer\timplementing\t11:00\t11:30",
		"slot\t\theld\t09:45\t10:40",
		"slot\t\tnone\t10:40\t11:00",
		"slot\t\theld\t11:00\t13:30",
		"waitingOn\t\tunknown\t10:40\t11:00",
	}, "\n")
	if got := timelineRows(t, store, unknownSpansQuery); got != wantSpans {
		t.Errorf("events.issue_state_spans of TL-2:\n got %s\nwant %s", got, wantSpans)
	}
	wantSegments := strings.Join([]string{
		"10:30\t10:32\tstage\timplementer\tqueued\t1",
		"10:32\t10:40\tstage\timplementer\tworking\t1",
		"10:40\t11:00\tunknown\tunknown\t\thole",
		"11:00\t11:20\tstage\timplementer\tworking\t2",
		"11:20\t11:30\tstage\timplementer\tidle\t2",
	}, "\n")
	if got := timelineRows(t, store, live); got != wantSegments {
		t.Errorf("events.issue_intervals of TL-2:\n got %s\nwant %s", got, wantSegments)
	}

	// The row's insert, with the feed, marks TL-2 changed, so a refresh stores the same segments.
	if err := admin.Exec(t.Context(), unknownHole); err != nil {
		t.Fatal(err)
	}
	settleTimeline(t, store)
	if got := timelineRows(t, store, stored); got != wantSegments {
		t.Errorf("events.issue_timeline of TL-2 after the refresh:\n got %s\nwant %s", got, wantSegments)
	}

	// Control: the views as the migration before this one makes them read through the hole.
	schema := store.Client(telemetrytest.Schema)
	for _, view := range []string{"issue_state_spans", "issue_intervals"} {
		if err := schema.Exec(t.Context(), statementIn(t, "20261222061856_design_gate_stepless.up.sql", "CREATE OR REPLACE VIEW events."+view+"\n")); err != nil {
			t.Fatal(err)
		}
	}
	if got := timelineRows(t, store, unknownSpansQuery); strings.Contains(got, "unknown") || !strings.Contains(got, "phase\timplementer\timplementing\t10:30\t11:30") {
		t.Errorf("control: events.issue_state_spans as 20261222061856 makes it gives TL-2's hole a span of its own:\n%s", got)
	}
	if got := timelineRows(t, store, live); strings.Contains(got, "unknown") || !strings.Contains(got, "10:32\t11:20\tstage\timplementer\tworking\t1") {
		t.Errorf("control: events.issue_intervals as 20261222061856 makes it does not read the hole as the implementer's work:\n%s", got)
	}
	for _, view := range []string{"issue_state_spans", "issue_intervals"} {
		if err := schema.Exec(t.Context(), timelineStatement(t, "CREATE OR REPLACE VIEW events."+view+"\n")); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAnUnknownIntervalChangesOnlyTheTimeItCovers: TL-9's implementing phase runs 10:00 to 12:00 on
// 2026-12-13 with no slot (its slot change is null) and ends at done; an unknown interval of TL on
// the next day, 10:40 to 11:00, meets only TL-9's open done span and its none slot span. Each span
// that meets no interval reads as before the interval's row, byte for byte; the done span is cut
// around it, with no slot span inside it; TL-9's visit (the implementer 10:00 to 12:00) and its
// segments read as before. Control: a cut that gives a none slot span's part inside an interval as
// a slot span, as aa6c87e5 did (with value `unknown`), drops the visit (events.stage_visits reads
// every slot span as a slot held), so the implementer's two hours read as a wait.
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

	spans := "SELECT field, value, formatDateTime(started_at, '%m-%d %H:%i'), ifNull(formatDateTime(ended_at, '%m-%d %H:%i'), '-') " +
		"FROM events.issue_state_spans WHERE project = 'TL' AND issue_key = 'TL-9' ORDER BY field, started_at"
	visits := on(visitsQuery, "TL-9")
	segments := on(intervalsQuery, "TL-9")
	beforeSpans := timelineRows(t, store, spans)
	beforeVisits := timelineRows(t, store, visits)
	beforeSegments := timelineRows(t, store, segments)
	if want := "phase\timplementing\t12-13 10:00\t12-13 12:00\nphase\tdone\t12-13 12:00\t-"; beforeSpans != want {
		t.Fatalf("events.issue_state_spans of TL-9 with no interval:\n got %s\nwant %s", beforeSpans, want)
	}
	if !strings.HasPrefix(beforeVisits, "implementer\t1\t10:00\tphase\t12:00\tphase\t120") {
		t.Fatalf("events.stage_visits of TL-9 with no interval: %s", beforeVisits)
	}

	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), strings.ReplaceAll(unknownHole, "2026-12-11", "2026-12-14")); err != nil {
		t.Fatal(err)
	}
	wantSpans := strings.Join([]string{
		"phase\timplementing\t12-13 10:00\t12-13 12:00",
		"phase\tdone\t12-13 12:00\t12-14 10:40",
		"phase\tunknown\t12-14 10:40\t12-14 11:00",
		"phase\tdone\t12-14 11:00\t-",
	}, "\n")
	if got := timelineRows(t, store, spans); got != wantSpans {
		t.Errorf("events.issue_state_spans of TL-9 with the interval:\n got %s\nwant %s", got, wantSpans)
	}
	if got := timelineRows(t, store, visits); got != beforeVisits {
		t.Errorf("events.stage_visits of TL-9 changed outside the interval:\n got %s\nwant %s", got, beforeVisits)
	}
	if got := timelineRows(t, store, segments); got != beforeSegments {
		t.Errorf("events.issue_intervals of TL-9 changed outside the interval:\n got %s\nwant %s", got, beforeSegments)
	}

	restore := changedView(t, store, "issue_state_spans", "arrayFilter(h -> s.1 != 'slot' OR s.4 = 'held', over)", "over")
	if got := timelineRows(t, store, visits); got == beforeVisits || strings.Contains(got, "implementer") {
		t.Errorf("control: with a slot span inside the interval for TL-9's none slot, events.stage_visits still gives TL-9's visit:\n%s", got)
	}
	if got := timelineRows(t, store, segments); got == beforeSegments {
		t.Errorf("control: with a slot span inside the interval for TL-9's none slot, events.issue_intervals still gives TL-9's segments:\n%s", got)
	}
	restore()
}

// TestAHeldSlotInsideAnIntervalKeepsThePhaseWaitingBeforeIt (Review11943's delta case): TL-10's
// implementing phase runs 10:00 to 12:00 on 2026-12-15; its slot is null at 10:00, held from 10:40
// and null again from 11:00, so with no interval its first 40 minutes are a wait for a slot and its
// visit starts at 10:40. An unknown interval of TL from 10:40 to 11:00 holds the whole held slot: its
// part inside is a slot span of `none`, so TL-10 still has a slot span and 10:00 to 10:40 is the same
// wait; 10:40 to 11:00 is `unknown`; and 11:00 to 12:00 is a wait too, as no part of the phase
// outside the interval meets a held slot (the visit's start, 10:40, is inside it). Control: the cut
// as 361c1531 made it, with no slot span inside the interval, leaves TL-10 no slot span at all, so
// its phase's visit starts at its entry and 10:00 to 10:40 reads as the implementer's stage.
func TestAHeldSlotInsideAnIntervalKeepsThePhaseWaitingBeforeIt(t *testing.T) {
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
	spans := "SELECT field, value, formatDateTime(started_at, '%H:%i'), ifNull(formatDateTime(ended_at, '%H:%i'), '-') " +
		"FROM events.issue_state_spans WHERE project = 'TL' AND issue_key = 'TL-10' ORDER BY field, started_at"
	waitBefore := "10:00\t10:40\twait\tslot\timplementer"
	if got, want := timelineRows(t, store, segments), waitBefore+"\n10:40\t12:00\tstage\timplementer\t1"; got != want {
		t.Fatalf("events.issue_intervals of TL-10 with no interval:\n got %s\nwant %s", got, want)
	}

	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), strings.ReplaceAll(unknownHole, "2026-12-11", "2026-12-15")); err != nil {
		t.Fatal(err)
	}
	wantSpans := strings.Join([]string{
		"phase\timplementing\t10:00\t10:40",
		"phase\tunknown\t10:40\t11:00",
		"phase\timplementing\t11:00\t12:00",
		"phase\tdone\t12:00\t-",
		"slot\tnone\t10:40\t11:00",
	}, "\n")
	if got := timelineRows(t, store, spans); got != wantSpans {
		t.Errorf("events.issue_state_spans of TL-10 with the interval:\n got %s\nwant %s", got, wantSpans)
	}
	wantSegments := strings.Join([]string{waitBefore, "10:40\t11:00\tunknown\tunknown\thole", "11:00\t12:00\twait\tslot\timplementer"}, "\n")
	if got := timelineRows(t, store, segments); got != wantSegments {
		t.Errorf("events.issue_intervals of TL-10 with the interval:\n got %s\nwant %s", got, wantSegments)
	}

	restore := changedView(t, store, "issue_state_spans", "arrayFilter(h -> s.1 != 'slot' OR s.4 = 'held', over)", "arrayFilter(h -> s.1 != 'slot', over)")
	if got := timelineRows(t, store, segments); strings.HasPrefix(got, waitBefore) {
		t.Errorf("control: with no slot span inside the interval, TL-10's first 40 minutes still read as a wait:\n%s", got)
	}
	restore()
}

// unknownVersion is this migration's version: a store of the release before it holds the history
// load's unknown rows and no table of their intervals.
const unknownVersion = 20261222065026

// TestTheMigrationMarksTheIssuesOfTheUnknownRowsStoredBeforeIt: on a store of the release before
// this migration, the history load wrote TL's hole (10:40 to 11:00 inside TL-2's first implementing
// phase) and the refresh stored TL-2's timeline without it; the migration copies the interval and
// marks TL's issues changed, so one refresh stores TL-2's `unknown` segment. Control: the
// migration's statements but the marks, as aa6c87e5 wrote it, copy the interval and leave the stored
// timeline as it was after a refresh, though the live view gives the interval.
func TestTheMigrationMarksTheIssuesOfTheUnknownRowsStoredBeforeIt(t *testing.T) {
	store := telemetrytest.Start(t, telemetrytest.EnvOptions())
	schema := store.Client(telemetrytest.Schema)
	if _, err := telemetry.MigrateBefore(t.Context(), schema, unknownVersion); err != nil {
		t.Fatalf("apply the migrations before %d: %v", unknownVersion, err)
	}
	store.StartReader(t)
	holdTimelineRefreshes(t, store)
	timelineIssues(t).send(store)
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), unknownHole); err != nil {
		t.Fatal(err)
	}
	settleTimeline(t, store)
	stored := strings.Replace(unknownSegmentsQuery, "%s", "events.issue_timeline", 1)
	live := strings.Replace(unknownSegmentsQuery, "%s", "events.issue_intervals", 1)
	before := store.Query(t, telemetrytest.Admin, stored)
	if strings.Contains(before, "unknown") {
		t.Fatalf("the release before the migration stores TL-2's hole as unknown:\n%s", before)
	}
	wantSegments := strings.Join([]string{
		"10:30\t10:32\tstage\timplementer\tqueued\t1",
		"10:32\t10:40\tstage\timplementer\tworking\t1",
		"10:40\t11:00\tunknown\tunknown\t\thole",
		"11:00\t11:20\tstage\timplementer\tworking\t2",
		"11:20\t11:30\tstage\timplementer\tidle\t2",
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
	if got := store.Query(t, telemetrytest.Admin, stored); got != before {
		t.Errorf("control: with no marks, the stored timeline of TL-2 changed after a refresh:\n got %s\nwant %s", got, before)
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
