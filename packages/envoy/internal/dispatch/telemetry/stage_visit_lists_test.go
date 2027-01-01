package telemetry_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
)

const (
	visitListsSeparateClocks  = "20261230200058_stage_visit_lists.up.sql"
	visitListsBeforeVisits    = "20261227063300_stage_visits_phase_session_end.up.sql"
	visitListsBeforeIntervals = "20261227012600_timeline_views_layered.up.sql"
)

// visitListsProjects are the projects the comparison reads: the timeline fixture's (TL), NXT's, whose
// results join visits and make check runs (some of them a private project's checks, HID's), and
// EDGE's.
var visitListsProjects = []string{"TL", "NXT", "EDGE"}

// TestTheVisitListsGiveTheFormerViewsRows: since 20261230200058_stage_visit_lists,
// events.stage_visits and events.issue_intervals read each issue's visits and their numbers from
// events.stage_visit_lists, and turn off ClickHouse's rewrite of AND chains. Each gives the columns,
// types and rows the view gave before: stage_visits as 20261227063300_stage_visits_phase_session_end
// writes it, and issue_intervals as 20261227012600_timeline_views_layered writes it, over that
// stage_visits. Both comparisons hold the clock fixed, so they include the columns that run to now.
// The live stage_visits definition must take that time from the lists and join the check at that
// instant to the open visit. Controls: lists that number each visit among all of its
// issue's, lists that give a check run of no role another stage, and issue_intervals that reads the
// check runs, each change the rows.
func TestTheVisitListsGiveTheFormerViewsRows(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "NXT", EventID: 1, Visibility: model.ProjectPublic}, {Project: "HID", EventID: 1, Visibility: model.ProjectPrivate}}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range slices.Concat(checkStepsFill, edgeFill) {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("fill NXT, HID and EDGE: %v", err)
		}
	}
	fixture := timelineIssues(t)
	fixture.state("TL-5", "2026-12-12T20:12:00Z", change("claim", nil, "working", "implementer"))
	atBoundary := fixture.result("TL-5", "TL-5", "2026-12-12T20:20:00.000Z", "ses_impl5", "implementer", "at-boundary", "aaaaaaaa", "pass")
	afterBoundary := fixture.result("TL-5", "TL-5", "2026-12-12T20:20:00.001Z", "ses_impl5", "implementer", "after-boundary", "aaaaaaaa", "pass")
	fixture.send(store)

	const at = "2026-12-12 20:20:00.000"
	start := func(view string) string { return "CREATE OR REPLACE VIEW events." + view + "\n" }
	lists := func(replacements ...string) {
		t.Helper()
		pinnedView(t, store, timelineStatement(t, start("stage_visit_lists")), "stage_visit_lists", "_after", at, replacements...)
	}
	intervals := func(replacements ...string) {
		t.Helper()
		pinnedView(t, store, timelineStatement(t, start("issue_intervals")), "issue_intervals", "_after", at,
			append([]string{"FROM events.stage_visit_lists\n", "FROM events.stage_visit_lists_after\n"}, replacements...)...)
	}
	lists()
	const liveLists = "FROM events.stage_visit_lists\n"
	const fixedLists = "FROM events.stage_visit_lists_after\n"
	copyView(t, store, timelineStatement(t, start("stage_visits")), "stage_visits", "_after", liveLists, fixedLists)
	pinnedView(t, store, migrationStatement(t, visitListsSeparateClocks, start("stage_visit_lists")), "stage_visit_lists", "_split", at)
	pinnedView(t, store, migrationStatement(t, visitListsSeparateClocks, start("stage_visits")), "stage_visits", "_split", at,
		liveLists, "FROM events.stage_visit_lists_split\n")
	visitRows := func(suffix string) []string {
		answer := store.Query(t, telemetrytest.Admin, "SELECT * FROM events.stage_visits"+suffix+
			" WHERE project IN ('"+strings.Join(visitListsProjects, "', '")+"')")
		if answer == "" {
			t.Fatalf("events.stage_visits%s gave no rows for %v", suffix, visitListsProjects)
		}
		rows := strings.Split(answer, "\n")
		slices.Sort(rows)
		return rows
	}
	if got, want := visitRows("_after"), visitRows("_split"); !slices.Equal(got, want) {
		t.Errorf("stage_visits with the lists' fixed clock differs from the former view at the same time (%d versus %d rows)", len(got), len(want))
	} else {
		t.Logf("stage_visits returned the same %d rows as the former view at %s", len(got), at)
	}
	boundary := "SELECT age_minutes, working_minutes, has(checks.id, '" + atBoundary + "'), has(checks.id, '" + afterBoundary + "')" +
		" FROM events.stage_visits_after WHERE project = 'TL' AND issue_key = 'TL-5' AND slug = 'tl-5-implementer'"
	if got, want := store.Query(t, telemetrytest.Admin, boundary), "10\t8\t1\t0"; got != want {
		t.Errorf("open visit at the lists' as_of, age, working time and checks at and after the boundary: got %q, want %q", got, want)
	}
	intervals()
	pinnedView(t, store, migrationStatement(t, visitListsBeforeVisits, start("stage_visits")), "stage_visits", "_before", at)
	pinnedView(t, store, migrationStatement(t, visitListsBeforeIntervals, start("issue_intervals")), "issue_intervals", "_before", at,
		"FROM events.stage_visits\n", "FROM events.stage_visits_before\n")

	for _, view := range []string{"stage_visits", "issue_intervals"} {
		columns := "SELECT name, type FROM system.columns WHERE database = 'events' AND table = '%s' ORDER BY position"
		got := store.Query(t, telemetrytest.Admin, strings.Replace(columns, "%s", view, 1))
		if want := store.Query(t, telemetrytest.Admin, strings.Replace(columns, "%s", view+"_before", 1)); got == "" || got != want {
			t.Errorf("events.%s's columns and types:\n got %s\nwant %s", view, got, want)
		}
	}
	const checkRuns = "SELECT countIf(vid LIKE 'check/%') FROM events.stage_visits_before WHERE project IN ('NXT', 'EDGE')"
	got := count(t, store, checkRuns)
	if got == 0 {
		t.Fatal("the issues of NXT and EDGE hold no check run to compare")
	}
	t.Logf("the issues of NXT and EDGE hold %d check runs", got)

	before := map[string]map[string]int{}
	for _, view := range []string{"stage_visits", "issue_intervals"} {
		before[view] = projectRows(t, store, "events."+view+"_before")
		for _, project := range visitListsProjects {
			if before[view][project] == 0 {
				t.Errorf("events.%s gives %s no row to compare", view, project)
			}
		}
	}
	differ := func(view string) (rows, missing, extra int) {
		t.Helper()
		after := projectRows(t, store, "events."+view+"_after")
		for row, n := range after {
			if !strings.Contains(row, "\t") {
				continue
			}
			rows += n
			extra += max(n-before[view][row], 0)
		}
		for row, n := range before[view] {
			if strings.Contains(row, "\t") {
				missing += max(n-after[row], 0)
			}
		}
		return rows, missing, extra
	}
	for _, view := range []string{"stage_visits", "issue_intervals"} {
		rows, missing, extra := differ(view)
		t.Logf("events.%s of %v: %d rows; %d of the former view's rows missing, %d rows it lacks", view, visitListsProjects, rows, missing, extra)
		if missing != 0 || extra != 0 {
			t.Errorf("events.%s: %d of the former view's rows missing and %d rows it lacks, want none", view, missing, extra)
		}
	}

	for _, control := range []struct {
		what   string
		change func(replacements ...string)
		from   string
		to     string
		views  []string
	}{
		{"lists that number each visit among all of its issue's", lists,
			"arrayEnumerateUniq(arrayMap(y -> (y.stage, if(startsWith(y.vid, 'check/')", "arrayEnumerate(arrayMap(y -> (y.stage, if(startsWith(y.vid, 'check/')",
			[]string{"stage_visits", "issue_intervals"}},
		{"lists that give a check run of no role another stage", lists,
			"if(r[1].stage = '', 'check', r[1].stage)", "if(r[1].stage = '', 'tester', r[1].stage)", []string{"stage_visits"}},
		{"issue_intervals that reads the check runs", intervals,
			"                )\n                WHERE NOT startsWith(vid, 'check/')\n", "                )\n", []string{"issue_intervals"}},
	} {
		control.change(control.from, control.to)
		for _, view := range control.views {
			_, missing, extra := differ(view)
			t.Logf("control: %s: events.%s has %d of the former view's rows missing, %d rows it lacks", control.what, view, missing, extra)
			if missing == 0 && extra == 0 {
				t.Errorf("control: with %s, events.%s still gives the former view's rows", control.what, view)
			}
		}
		control.change()
	}
}

func pinnedView(t *testing.T, store *telemetrytest.Store, statement, view, suffix, at string, replacements ...string) {
	t.Helper()
	copyView(t, store, statement, view, suffix, append([]string{
		"now64(3, 'UTC') AS as_of", "toDateTime64('" + at + "', 3, 'UTC') AS as_of",
	}, replacements...)...)
}

func copyView(t *testing.T, store *telemetrytest.Store, statement, view, suffix string, replacements ...string) {
	t.Helper()
	name := "events." + view + suffix
	pairs := append([]string{
		"CREATE OR REPLACE VIEW events." + view + "\n", "CREATE OR REPLACE VIEW " + name + "\n",
	}, replacements...)
	for i := 0; i+1 < len(pairs); i += 2 {
		if n := strings.Count(statement, pairs[i]); n != 1 {
			t.Fatalf("events.%s's statement holds %q %d times, want once", view, pairs[i], n)
		}
		statement = strings.Replace(statement, pairs[i], pairs[i+1], 1)
	}
	if err := store.Client(telemetrytest.Schema).Exec(t.Context(), statement); err != nil {
		t.Fatalf("make %s: %v", name, err)
	}
	// t.Context() is canceled before the test's cleanups run, so the drop takes its own context.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := store.Client(telemetrytest.Admin).Exec(ctx, "DROP VIEW IF EXISTS "+name+" SYNC"); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
}

// projectRows reads every column of view's rows of visitListsProjects, as the admin login: each
// row's hash with its project and its count, and each project's number of rows under its own name.
func projectRows(t *testing.T, store *telemetrytest.Store, view string) map[string]int {
	t.Helper()
	rows := map[string]int{}
	answer := store.Query(t, telemetrytest.Admin, "SELECT project, hex(sipHash128(toString(tuple(*)))), count() FROM "+view+
		" WHERE project IN ('"+strings.Join(visitListsProjects, "', '")+"') GROUP BY 1, 2")
	for line := range strings.Lines(answer) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(fields) != 3 {
			t.Fatalf("the rows of %s answered %q", view, line)
		}
		n, err := strconv.Atoi(fields[2])
		if err != nil {
			t.Fatalf("the rows of %s answered %q", view, line)
		}
		rows[fields[0]+"\t"+fields[1]] += n
		rows[fields[0]] += n
	}
	return rows
}
