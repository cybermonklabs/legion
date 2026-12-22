package telemetry_test

import (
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
// claim's with its role, the slot's and the none spans' too); the live and the stored timeline give
// the interval as an `unknown` segment, the implementer's visit is two visits around it, and the
// insert of the row alone makes the stored timeline compute TL-2 again. Controls: the two views as
// 20261222061856_design_gate_stepless makes them read the hole as the state before it, and without
// events.timeline_changes_unknown_mv the stored timeline keeps TL-2's segments as they were.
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
		"slot\t\tunknown\t10:40\t11:00",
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
