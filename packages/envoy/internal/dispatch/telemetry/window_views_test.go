package telemetry_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
)

const windowViewsWindow = "issues = 'SW-%', since = '2026-12-10 00:00:00', until = '2026-12-17 00:00:00'"

type windowViewsRow struct {
	Project    string           `json:"project"`
	IssueKey   string           `json:"issue_key"`
	Visits     []map[string]any `json:"visits"`
	Segments   []map[string]any `json:"segments"`
	Life       map[string]any   `json:"life"`
	ComputedAt string           `json:"computed_at"`
}

func windowViewsLife(issueType, filed, done string) map[string]any {
	life := map[string]any{"issue_type": issueType, "filed_at": at(filed), "done_at": nil}
	if done != "" {
		life["done_at"] = at(done)
	}
	return life
}

func wideVisit(t *testing.T, number int, started, ended string) map[string]any {
	t.Helper()
	element := visit(t, "bug", "implementer", number, started, ended, "")
	element["issue_done"] = true
	element["vid"], element["session"], element["model"] = strings.Repeat("v", 60), strings.Repeat("s", 30), "claude-opus-4-8"
	element["sessions"] = []string{strings.Repeat("a", 30), strings.Repeat("b", 30), strings.Repeat("c", 30)}
	element["start_record"], element["end_record"], element["step_id"] = strings.Repeat("r", 36), strings.Repeat("e", 36), strings.Repeat("p", 36)
	element["return_reason"] = strings.Repeat("The reviewer sent the change back. ", 12)
	checks := make([]map[string]any, 4)
	for i := range checks {
		checks[i] = map[string]any{"at": at(ended), "id": strings.Repeat("i", 36), "stage": "implementer", "session": strings.Repeat("s", 30),
			"check_issue": "SW-4", "check": strings.Repeat("c", 24), "commit": strings.Repeat("f", 40), "verdict": "pass"}
	}
	element["checks"] = checks
	return element
}

func windowViewsRows(t *testing.T) (first, later []windowViewsRow) {
	t.Helper()
	var wide []map[string]any
	var wideSegments []map[string]any
	for i := range 10 {
		started, ended := wideAt(t, 2*i), wideAt(t, 2*i+1)
		wide = append(wide, wideVisit(t, i+1, started, ended))
		wideSegments = append(wideSegments, segment(t, "bug", 2*i+1, "stage", "implementer", started, ended, false),
			segment(t, "bug", 2*i+2, "wait", "handover", ended, wideAt(t, 2*i+2), false))
	}
	for _, element := range wideSegments {
		element["detail"], element["ref"], element["person"] = strings.Repeat("d", 120), strings.Repeat("r", 36), "legion-implementer"
	}
	noStart := map[string]any{"issue_type": "feature", "stage": "designer", "visit": 1, "ended_at": at("12-12 11:00")}
	waits := visit(t, "feature", "writer", 1, "12-12 11:00", "", "")
	waits["wait_at"] = []string{at("12-12 12:00")}
	doneOpen := visit(t, "bug", "reviewer", 1, "12-15 09:00", "", "")
	doneOpen["issue_done"] = true
	first = []windowViewsRow{
		{Project: "SW", IssueKey: "SW-1", ComputedAt: at("12-11 12:05"), Life: windowViewsLife("feature", "12-11 08:00", "12-11 12:00"),
			Visits: []map[string]any{
				visit(t, "feature", "architect", 1, "12-11 08:30", "12-11 09:30", ""),
				visit(t, "feature", "implementer", 1, "12-11 09:30", "12-11 11:30", ""),
			},
			Segments: []map[string]any{
				segment(t, "feature", 1, "wait", "before first stage", "12-11 08:00", "12-11 08:30", false),
				segment(t, "feature", 2, "stage", "architect", "12-11 08:30", "12-11 09:30", false),
				segment(t, "feature", 3, "stage", "implementer", "12-11 09:30", "12-11 11:30", false),
				segment(t, "feature", 4, "wait", "merge", "12-11 11:30", "12-11 12:00", false),
			}},
		{Project: "SW", IssueKey: "SW-2", ComputedAt: at("12-10 06:05"), Life: windowViewsLife("bug", "12-08 10:00", "12-10 06:00"),
			Visits: []map[string]any{
				visit(t, "bug", "implementer", 1, "12-08 10:00", "12-09 22:00", ""),
				visit(t, "bug", "reviewer", 1, "12-09 22:00", "12-10 02:00", ""),
			},
			Segments: []map[string]any{
				segment(t, "bug", 1, "stage", "implementer", "12-08 10:00", "12-09 22:00", false),
				segment(t, "bug", 2, "stage", "reviewer", "12-09 22:00", "12-10 02:00", false),
				segment(t, "bug", 3, "wait", "handover", "12-10 02:00", "12-10 06:00", false),
			}},
		{Project: "SW", IssueKey: "SW-3", ComputedAt: at("12-16 13:00"), Life: windowViewsLife("feature", "12-14 09:00", ""),
			Visits: []map[string]any{
				visit(t, "feature", "implementer", 1, "12-14 09:00", "12-14 11:00", ""),
				visit(t, "feature", "tester", 1, "12-16 12:00", "", ""),
			},
			Segments: []map[string]any{
				segment(t, "feature", 1, "stage", "implementer", "12-14 09:00", "12-14 11:00", false),
				segment(t, "feature", 2, "wait", "handover", "12-14 11:00", "12-16 12:00", false),
				segment(t, "feature", 3, "stage", "tester", "12-16 12:00", "12-16 13:00", true),
			}},
		{Project: "SW", IssueKey: "SW-4", ComputedAt: at("11-21 06:05"), Life: windowViewsLife("bug", "11-20 08:00", "11-21 06:00"),
			Visits: wide, Segments: wideSegments},
		{Project: "SW", IssueKey: "SW-5", ComputedAt: at("12-18 10:00"), Life: windowViewsLife("bug", "12-18 09:00", ""),
			Visits: []map[string]any{visit(t, "bug", "implementer", 1, "12-18 09:30", "", "")},
			Segments: []map[string]any{
				segment(t, "bug", 1, "wait", "before first stage", "12-18 09:00", "12-18 09:30", false),
				segment(t, "bug", 2, "stage", "implementer", "12-18 09:30", "12-18 10:00", true),
			}},
		{Project: "SW", IssueKey: "SW-6", ComputedAt: at("12-13 10:00"), Life: windowViewsLife("feature", "12-12 10:00", ""),
			Visits: []map[string]any{noStart, waits},
			Segments: []map[string]any{
				segment(t, "feature", 1, "wait", "before first stage", "12-12 10:00", "12-12 11:00", false),
				segment(t, "feature", 2, "stage", "writer", "12-12 11:00", "12-13 10:00", true),
			}},
		{Project: "SW", IssueKey: "SW-7", ComputedAt: at("12-12 09:05"), Life: windowViewsLife("bug", "12-12 08:00", "12-12 09:00"),
			Visits:   []map[string]any{visit(t, "bug", "implementer", 1, "12-12 08:00", "12-12 09:00", "")},
			Segments: []map[string]any{segment(t, "bug", 1, "stage", "implementer", "12-12 08:00", "12-12 09:00", false)}},
		{Project: "SW", IssueKey: "SW-8", ComputedAt: at("12-15 10:05"), Life: windowViewsLife("bug", "12-15 08:00", "12-15 10:00"),
			Visits: []map[string]any{visit(t, "bug", "implementer", 1, "12-15 08:00", "12-15 09:00", ""), doneOpen},
			Segments: []map[string]any{
				segment(t, "bug", 1, "stage", "implementer", "12-15 08:00", "12-15 09:00", false),
				segment(t, "bug", 2, "stage", "reviewer", "12-15 09:00", "12-15 10:00", false),
			}},
		{Project: "SX", IssueKey: "SX-1", ComputedAt: at("12-11 09:05"), Life: windowViewsLife("bug", "12-11 08:00", "12-11 09:00"),
			Visits:   []map[string]any{visit(t, "bug", "implementer", 1, "12-11 08:00", "12-11 09:00", "")},
			Segments: []map[string]any{segment(t, "bug", 1, "stage", "implementer", "12-11 08:00", "12-11 09:00", false)}},
	}
	later = []windowViewsRow{
		{Project: "SW", IssueKey: "SW-7", ComputedAt: at("12-13 09:05"), Life: windowViewsLife("bug", "12-12 08:00", "12-12 08:30"),
			Visits:   []map[string]any{visit(t, "bug", "implementer", 1, "12-12 08:00", "12-12 08:30", "")},
			Segments: []map[string]any{segment(t, "bug", 1, "stage", "implementer", "12-12 08:00", "12-12 08:30", false)}},
	}
	return first, later
}

func wideAt(t *testing.T, step int) string {
	t.Helper()
	return fixtureTime(t, "11-20 08:00").Add(time.Duration(step) * time.Hour).Format("01-02 15:04")
}

func openStart(minutes string) string {
	return "toStartOfMinute(now64(3, 'UTC') - toIntervalMillisecond(toInt64(round(" + minutes + " * 60000))) + toIntervalSecond(30))"
}

func TestTheWindowViewsReadTheFieldsTheyCountAlone(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.MigrateSchema(t)
	store.GrantReaders(t)
	holdTimelineRefreshes(t, store)
	admin, schema := store.Client(telemetrytest.Admin), store.Client(telemetrytest.Schema)
	exec := func(statement string) {
		t.Helper()
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	insert := func(rows []windowViewsRow) {
		t.Helper()
		var lines strings.Builder
		for _, row := range rows {
			line, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			lines.Write(line)
			lines.WriteByte('\n')
		}
		exec("INSERT INTO events.issue_timeline_rows (project, issue_key, visits, segments, life, computed_at) FORMAT JSONEachRow\n" + lines.String())
	}
	first, later := windowViewsRows(t)
	insert(first)
	insert(later)
	exec("INSERT INTO events.issue_timeline_rows (project, issue_key, visits, segments, life, computed_at) " +
		"SELECT r.project, concat('SW-', toString(1000 + n.number)), r.visits, r.segments, r.life, r.computed_at " +
		"FROM (SELECT * FROM events.issue_timeline_rows FINAL WHERE project = 'SW' AND issue_key = 'SW-4') AS r CROSS JOIN numbers(300) AS n")

	stats := "SELECT issue_type, kind, segment, ended, p50_minutes, p90_minutes, hours, share FROM events.stage_stats(" + windowViewsWindow + ") " +
		"WHERE project = 'SW' ORDER BY issue_type, kind, segment"
	summaries := "SELECT issue_type, finished, finished_last_7_days, p50_hours_to_finish, p90_hours_to_finish, open_visits, " +
		openStart("oldest_open_visit_minutes") + ", arrayMap(m -> " + openStart("m") + ", open_visit_minutes), largest_segment, largest_share, waiting_visits " +
		"FROM events.issue_type_summaries(" + windowViewsWindow + ") WHERE project = 'SW' ORDER BY issue_type"
	type reading struct {
		rows  string
		bytes int
	}
	readViews := func() (reading, reading) {
		t.Helper()
		return reading{timelineRows(t, store, stats), timedRead(t, store, telemetrytest.DispatchReader, stats).bytes},
			reading{timelineRows(t, store, summaries), timedRead(t, store, telemetrytest.DispatchReader, summaries).bytes}
	}
	statsNow, summariesNow := readViews()

	wantStats := strings.Join([]string{
		"bug\tstage\timplementer\t2\t45\t57\t1.5\t0.17647058823529413",
		"bug\tstage\treviewer\t1\t240\t240\t3\t0.35294117647058826",
		"bug\twait\thandover\t1\t240\t240\t4\t0.47058823529411764",
		"feature\tstage\tarchitect\t1\t60\t60\t1\t0.005649717514124294",
		"feature\tstage\timplementer\t2\t120\t120\t4\t0.022598870056497175",
		"feature\tstage\ttester\t0\t\\N\t\\N\t12\t0.06779661016949153",
		"feature\tstage\twriter\t0\t\\N\t\\N\t109\t0.615819209039548",
		"feature\twait\tbefore first stage\t2\t45\t57\t1.5\t0.00847457627118644",
		"feature\twait\thandover\t1\t2940\t2940\t49\t0.2768361581920904",
		"feature\twait\tmerge\t1\t30\t30\t0.5\t0.002824858757062147",
	}, "\n")
	if statsNow.rows != wantStats {
		t.Errorf("events.stage_stats over SW:\n got %s\nwant %s", statsNow.rows, wantStats)
	}
	wantSummaries := strings.Join([]string{
		"bug\t3\t3\t2\t35.599999999999994\t1\t2026-12-18 09:30:00\t['2026-12-18 09:30:00']\twait handover\t0.47058823529411764\t0",
		"feature\t1\t1\t4\t4\t1\t2026-12-16 12:00:00\t['2026-12-16 12:00:00']\tstage writer\t0.615819209039548\t1",
	}, "\n")
	if summariesNow.rows != wantSummaries {
		t.Errorf("events.issue_type_summaries over SW:\n got %s\nwant %s", summariesNow.rows, wantSummaries)
	}

	for _, before := range []struct{ file, view string }{
		{"20261222030000_issue_timeline.up.sql", "stage_stats"},
		{"20261222150034_handoff_waits.up.sql", "issue_type_summaries"},
	} {
		if err := schema.Exec(t.Context(), migrationStatement(t, before.file, "CREATE OR REPLACE VIEW events."+before.view+"\n")); err != nil {
			t.Fatalf("make events.%s as %s wrote it: %v", before.view, before.file, err)
		}
	}
	statsBefore, summariesBefore := readViews()
	for _, view := range []string{"stage_stats", "issue_type_summaries"} {
		if err := schema.Exec(t.Context(), timelineStatement(t, "CREATE OR REPLACE VIEW events."+view+"\n")); err != nil {
			t.Fatalf("restore events.%s: %v", view, err)
		}
	}

	for _, view := range []struct {
		name        string
		now, before reading
	}{{"stage_stats", statsNow, statsBefore}, {"issue_type_summaries", summariesNow, summariesBefore}} {
		t.Logf("events.%s over SW's window: %d bytes read, %d by the whole arrays", view.name, view.now.bytes, view.before.bytes)
		if view.now.rows != view.before.rows {
			t.Errorf("events.%s's rows differ from the whole arrays' read:\n   now %s\nbefore %s", view.name, view.now.rows, view.before.rows)
		}
		if view.now.bytes*5 >= view.before.bytes {
			t.Errorf("events.%s read %d bytes, the read of the whole arrays %d: want under a fifth", view.name, view.now.bytes, view.before.bytes)
		}
	}
}
