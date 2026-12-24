package telemetry_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const unknownHole = "INSERT INTO events.legion_state_events (deployment, project, state_id, run, seq, first_seq, last_seq, at, more, kind, issue_key, event, project_key, written_at) " +
	"VALUES ('fill', 'TL', 'observations', 'hole', 7, 7, 7, '2026-12-11 10:40:00.000', 0, 'unknown', '', " +
	`'{"seq": 7, "from": "2026-12-11T10:40:00+00:00", "kind": "unknown", "cause": "hole", "until": "2026-12-11T11:00:00+00:00", "reason": "gap"}', 'TL', now64(3, 'UTC'))`

const (
	unknownSegmentsQuery = "SELECT formatDateTime(from_at, '%H:%i'), formatDateTime(to_at, '%H:%i'), kind, segment, state, detail " +
		"FROM %s WHERE project = 'TL' AND issue_key = 'TL-2' AND from_at >= '2026-12-11 10:30:00' AND to_at <= '2026-12-11 11:30:00' ORDER BY from_at"
	unknownClaim = "CAST((h.1, h.2, 0, 'unknown'"
)

func issueReads(t *testing.T, store *telemetrytest.Store, issue string) (spans, visits, segments string) {
	t.Helper()
	spans = timelineRows(t, store, "SELECT field, role, step, value, started_at, ended_at FROM events.issue_state_spans "+
		"WHERE project = 'TL' AND issue_key = '"+issue+"' ORDER BY field, role, step, started_at, value")
	return spans, timelineRows(t, store, on(visitsQuery, issue)), timelineRows(t, store, on(intervalsQuery, issue))
}

func TestTheTimelineReadsTheHistoryLoadsUnknownIntervals(t *testing.T) {
	store := fixtureStore(t)
	admin := store.Client(telemetrytest.Admin)
	stored := strings.Replace(unknownSegmentsQuery, "%s", "events.issue_timeline", 1)
	live := strings.Replace(unknownSegmentsQuery, "%s", "events.issue_intervals", 1)
	settleTimeline(t, store)
	before := timelineRows(t, store, stored)
	spansBefore, visitsBefore, _ := issueReads(t, store, "TL-2")

	restoreFeed := changedFeed(t, store, "timeline_changes_unknown_mv")
	if err := admin.Exec(t.Context(), unknownHole); err != nil {
		t.Fatal(err)
	}
	settleTimeline(t, store)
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

	if err := admin.Exec(t.Context(), unknownHole); err != nil {
		t.Fatal(err)
	}
	settleTimeline(t, store)
	if got := timelineRows(t, store, stored); got != wantSegments {
		t.Errorf("events.issue_timeline of TL-2 after the refresh:\n got %s\nwant %s", got, wantSegments)
	}

	schema := store.Client(telemetrytest.Schema)
	if err := schema.Exec(t.Context(), statementIn(t, "20261222150106_design_gate_stepless.up.sql", "CREATE OR REPLACE VIEW events.issue_intervals\n")); err != nil {
		t.Fatal(err)
	}
	if got := timelineRows(t, store, live); strings.Contains(got, "unknown") || !strings.Contains(got, "10:32\t11:20\tstage\timplementer\tworking\t1") {
		t.Errorf("control: events.issue_intervals as 20261222150106 makes it does not read the hole as the implementer's work:\n%s", got)
	}
	if err := schema.Exec(t.Context(), timelineStatement(t, "CREATE OR REPLACE VIEW events.issue_intervals\n")); err != nil {
		t.Fatal(err)
	}
}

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

const unknownVersion = 20261222150227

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
		"11:00\t11:20\tstage\timplementer\tworking\t1",
		"11:20\t11:30\tstage\timplementer\tidle\t1",
	}, "\n")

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

	if _, err := telemetry.Migrate(t.Context(), schema, func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }); err != nil {
		t.Fatalf("apply the migration %d: %v", unknownVersion, err)
	}
	refreshTimeline(t, store)
	if got := store.Query(t, telemetrytest.Admin, stored); got != wantSegments {
		t.Errorf("the stored timeline of TL-2 after the migration and one refresh:\n got %s\nwant %s", got, wantSegments)
	}
}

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
