package telemetry_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const (
	scopedProject  = "SC"
	scopedPrivate  = "SX"
	scopedFiller   = "FL"
	scopedFill     = 40000
	scopedFlatFill = 100000
	scopedIssues   = "'SC-1', 'SC-2', 'SX-1'"
	openMinutes    = " REPLACE (if(open = 1, NULL, to_at) AS to_at, if(open = 1, NULL, minutes) AS minutes)"
)

var scopedForms = []struct{ name, public, stable string }{
	{"issue_timeline_scoped", "issue_timeline_public", openMinutes},
	{"issue_intervals_scoped", "issue_intervals_public", openMinutes},
	{"issue_state_spans_scoped", "issue_state_spans_public", ""},
	{"issue_pull_requests_scoped", "issue_pull_requests_public", ""},
	{"stage_visits_scoped", "stage_visits_public", " REPLACE (age_minutes IS NULL AS age_minutes)"},
	{"issue_lives_scoped", "issue_lives_public", ""},
}

func scopedCheck(when, id, issue, check, commit string) map[string]any {
	return map[string]any{"at": at(when), "id": id, "check_issue": issue, "check": check, "commit": commit, "verdict": "pass"}
}

func scopedStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.MigrateSchema(t)
	store.GrantReaders(t)
	holdTimelineRefreshes(t, store)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: scopedProject, Visibility: model.ProjectPublic, EventID: 1, Repositories: []string{"acme/app", "acme/shared"}},
		{Project: scopedPrivate, Visibility: model.ProjectPrivate, EventID: 1, Repositories: []string{"acme/secret", "acme/shared"}},
		{Project: scopedFiller, Visibility: model.ProjectPublic, EventID: 1},
	}); err != nil {
		t.Fatalf("store the projects' snapshot: %v", err)
	}
	admin := store.Client(telemetrytest.Admin)
	exec := func(statement string) {
		t.Helper()
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	implementer := visit(t, "feature", "implementer", 1, "12-15 08:40", "12-15 09:30", "B6")
	implementer["checks"] = []map[string]any{scopedCheck("12-15 09:20", "r1", "SC-1", "build", "c1"), scopedCheck("12-15 09:25", "r2", "SX-9", "build", "c1")}
	privateRun := visit(t, "feature", "tester", 1, "12-15 10:00", "12-15 10:05", "")
	privateRun["vid"], privateRun["checks"] = "check/r3", []map[string]any{scopedCheck("12-15 10:05", "r3", "SX-9", "lint", "c2")}
	publicRun := visit(t, "feature", "tester", 2, "12-15 10:10", "12-15 10:15", "")
	publicRun["vid"], publicRun["checks"] = "check/r4", []map[string]any{scopedCheck("12-15 10:15", "r4", "SC-1", "build", "c1")}
	mergeQueue := segment(t, "feature", 2, "wait", "merge queue", "12-15 08:30", "12-15 08:40", false)
	mergeQueue["ref"] = "pr/acme/shared#3"
	approval := segment(t, "feature", 4, "wait", "code owner approval", "12-15 09:30", "12-15 10:45", false)
	approval["ref"] = "pr/acme/app#7"
	span := func(field, role, value, started, ended string) map[string]any {
		element := map[string]any{"field": field, "role": role, "value": value, "started_at": at(started)}
		if ended != "" {
			element["ended_at"] = at(ended)
		}
		return element
	}
	type storedRow struct {
		Project      string           `json:"project"`
		IssueKey     string           `json:"issue_key"`
		Visits       []map[string]any `json:"visits"`
		Segments     []map[string]any `json:"segments"`
		Life         map[string]any   `json:"life"`
		Spans        []map[string]any `json:"spans"`
		PullRequests []map[string]any `json:"pull_requests"`
		ComputedAt   string           `json:"computed_at"`
	}
	rows := []storedRow{
		{Project: scopedProject, IssueKey: "SC-1", ComputedAt: at("12-15 11:00"),
			Life: map[string]any{"issue_type": "feature", "filed_at": at("12-15 08:00"), "done_at": nil},
			Visits: []map[string]any{visit(t, "feature", "architect", 1, "12-15 08:00", "12-15 08:30", ""), implementer, privateRun, publicRun,
				visit(t, "feature", "tester", 3, "12-15 10:45", "", "")},
			Segments: []map[string]any{segment(t, "feature", 1, "stage", "architect", "12-15 08:00", "12-15 08:30", false), mergeQueue,
				segment(t, "feature", 3, "stage", "implementer", "12-15 08:40", "12-15 09:30", false), approval,
				segment(t, "feature", 5, "stage", "tester", "12-15 10:45", "12-15 11:00", true)},
			Spans:        []map[string]any{span("claim", "implementer", "working", "12-15 08:40", "12-15 09:30"), span("phase", "", "held", "12-15 09:30", "")},
			PullRequests: []map[string]any{storedPull("acme/app", 7, "12-15 08:00", "12-15 10:00"), storedPull("acme/shared", 3, "12-15 08:10", "")}},
		{Project: scopedProject, IssueKey: "SC-2", ComputedAt: at("12-16 11:05"),
			Life:         map[string]any{"issue_type": "bug", "filed_at": at("12-16 09:00"), "done_at": at("12-16 11:00")},
			Visits:       []map[string]any{visit(t, "bug", "implementer", 1, "12-16 09:00", "12-16 10:00", ""), visit(t, "bug", "reviewer", 1, "12-16 10:00", "12-16 11:00", "")},
			Segments:     []map[string]any{segment(t, "bug", 1, "stage", "implementer", "12-16 09:00", "12-16 10:00", false), segment(t, "bug", 2, "stage", "reviewer", "12-16 10:00", "12-16 11:00", false)},
			Spans:        []map[string]any{span("claim", "reviewer", "working", "12-16 10:00", "12-16 11:00")},
			PullRequests: []map[string]any{storedPull("acme/app", 8, "12-16 09:30", "12-16 10:50")}},
		{Project: scopedPrivate, IssueKey: "SX-1", ComputedAt: at("12-15 10:05"),
			Life:         map[string]any{"issue_type": "bug", "filed_at": at("12-15 09:00"), "done_at": nil},
			Visits:       []map[string]any{visit(t, "bug", "implementer", 1, "12-15 09:00", "", "")},
			Segments:     []map[string]any{segment(t, "bug", 1, "stage", "implementer", "12-15 09:00", "12-15 10:00", true)},
			Spans:        []map[string]any{span("claim", "implementer", "working", "12-15 09:00", "")},
			PullRequests: []map[string]any{storedPull("acme/secret", 5, "12-15 09:00", "")}},
	}
	var stored strings.Builder
	for _, row := range rows {
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		stored.Write(line)
		stored.WriteByte('\n')
	}
	exec("INSERT INTO events.issue_timeline_rows (project, issue_key, visits, segments, life, spans, pull_requests, computed_at) FORMAT JSONEachRow\n" + stored.String())
	exec(fmt.Sprintf("INSERT INTO events.issue_timeline_rows (project, issue_key, visits, segments, life, spans, pull_requests, through, computed_at) "+
		"SELECT '%[1]s', concat('%[1]s-', toString(n.number)), r.visits, r.segments, r.life, r.spans, r.pull_requests, r.through, r.computed_at "+
		"FROM events.issue_timeline_rows AS r CROSS JOIN numbers(%[2]d) AS n WHERE r.issue_key = 'SC-1'", scopedFiller, scopedFill))

	inProgress := strings.Replace(wholeIssue("SC-1", "Scoped one"), `"status":"todo"`, `"status":"in_progress"`, 1)
	done := strings.Replace(wholeIssue("SC-2", "Scoped two"), `"status":"todo"`, `"status":"done"`, 1)
	for _, event := range []struct {
		id                         int
		kind, project, issue, when string
		payload                    string
	}{
		{9701, "issue.created", scopedProject, "SC-1", "12-15 08:00", wholeIssue("SC-1", "Scoped one")},
		{9702, "issue.updated", scopedProject, "SC-1", "12-15 08:40", inProgress},
		{9703, "issue.created", scopedProject, "SC-2", "12-16 09:00", wholeIssue("SC-2", "Scoped two")},
		{9704, "issue.updated", scopedProject, "SC-2", "12-16 11:00", done},
		{9705, "result.recorded", scopedProject, "SC-1", "12-15 09:25", `{"issue":"SX-9","check":"build"}`},
		{9706, "result.recorded", scopedProject, "SC-1", "12-15 09:20", `{"issue":"SC-1","check":"build"}`},
		{9801, "issue.created", scopedPrivate, "SX-1", "12-15 09:00", wholeIssue("SX-1", "Private one")},
	} {
		dispatchRow(t, store, liveEvents, event.id, event.kind, event.project, event.issue, at(event.when), event.payload)
	}
	exec(fmt.Sprintf("INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at) "+
		"SELECT 2000000 + number, 'issue.created', '%[1]s', concat('%[1]s-', toString(number)), '', 'user', 'ann@example.com', toDateTime64('%[2]s', 3, 'UTC'), "+
		"replaceOne('%[3]s', '%[1]s-0', concat('%[1]s-', toString(number))), '', '%[1]s', '', [], now64(3) FROM numbers(%[4]d)",
		scopedFiller, at("12-15 09:00"), wholeIssue(scopedFiller+"-0", "Filler"), scopedFlatFill))

	exec(`INSERT INTO events.ci_runs (repository, run_id, run_attempt, action, action_rank, conclusion, name, event, run_started_at, updated_at, received_at, written_at) VALUES
    ('acme/app', 100, 1, 'completed', 3, 'success', 'CI', 'pull_request', '2026-12-15 10:00:00', '2026-12-15 10:10:00', now64(3), '2026-12-22 00:00:00'),
    ('acme/app', 101, 1, 'completed', 3, 'failure', 'CI', 'pull_request', '2026-12-15 11:00:00', '2026-12-15 11:20:00', now64(3), '2026-12-22 00:00:00'),
    ('acme/shared', 300, 1, 'completed', 3, 'success', 'Deploy', 'push', '2026-12-15 12:00:00', '2026-12-15 12:05:00', now64(3), '2026-12-22 00:00:00'),
    ('acme/secret', 400, 1, 'completed', 3, 'success', 'CI', 'push', '2026-12-15 13:00:00', '2026-12-15 13:05:00', now64(3), '2026-12-22 00:00:00')`)
	exec(fmt.Sprintf("INSERT INTO events.ci_runs (repository, run_id, run_attempt, action, action_rank, conclusion, name, event, run_started_at, updated_at, received_at, written_at) "+
		"SELECT concat('fill/r', toString(number %% 50)), number, 1, 'completed', 3, 'success', 'CI', 'push', "+
		"toDateTime64('2026-12-15 10:00:00', 3, 'UTC'), toDateTime64('2026-12-15 10:10:00', 3, 'UTC'), now64(3), toDateTime64('2026-12-20 00:00:00', 3, 'UTC') FROM numbers(%d)", scopedFlatFill))
	return store
}

func sameRows(t *testing.T, store *telemetrytest.Store, login telemetry.Login, form, view string) string {
	t.Helper()
	got, want := store.Query(t, login, form+" ORDER BY ALL"), store.Query(t, login, view+" ORDER BY ALL")
	if got == "" {
		t.Errorf("%s gives no row, so its check proves nothing", form)
	}
	if got != want {
		t.Errorf("%s as %s gives\n%s\nwant the rows of %s\n%s", form, login.User, got, view, want)
	}
	return got
}

func describedColumns(t *testing.T, store *telemetrytest.Store, table string) string {
	t.Helper()
	var columns []string
	for line := range strings.Lines(store.Query(t, telemetrytest.Admin, "DESCRIBE TABLE events."+table)) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		columns = append(columns, fields[0]+" "+fields[1])
	}
	return strings.Join(columns, ", ")
}

func rowsRead(t *testing.T, store *telemetrytest.Store, login telemetry.Login, query string) int {
	t.Helper()
	comment := "scoped-" + uuid.NewString()
	if _, err := store.Client(login).Query(t.Context(), "SELECT count() FROM ("+query+") SETTINGS log_comment = '"+comment+"' FORMAT Null"); err != nil {
		t.Fatalf("%s as %s: %v", query, login.User, err)
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	return count(t, store, "SELECT read_rows FROM system.query_log WHERE log_comment = '"+comment+"' AND type = 'QueryFinish' AND is_initial_query")
}

func TestScopedInterfaces(t *testing.T) {
	store := scopedStore(t)
	t.Run("TestEachScopedFormGivesItsPublicViewsRowsOfTheIssueOrTheProject", func(t *testing.T) {
		scopedFormsGiveTheirViewsRows(t, store)
	})
	t.Run("TestEachKeyFormGivesItsPublicViewsRowsOfTheKeys", func(t *testing.T) {
		keyFormsGiveTheirViewsRows(t, store)
	})
	t.Run("TestAKeyListAWithAliasComputesSetsTheParameter", func(t *testing.T) {
		keyListFromAWithAlias(t, store)
	})
	t.Run("TestTheBoardFormsGiveTheFigureViewsRowsOfTheBoardsIssues", func(t *testing.T) {
		boardFormsGiveTheFigureViewsRows(t, store)
	})
	t.Run("TestNoScopedFormGivesARowOfAPrivateProject", func(t *testing.T) {
		scopedFormsKeepPrivateProjectsOut(t, store)
	})
	t.Run("TestEachScopedFormReadsItsScopeByTheSortKey", func(t *testing.T) {
		scopedFormsReadByKey(t, store)
	})
}

func scopedFormsGiveTheirViewsRows(t *testing.T, store *telemetrytest.Store) {
	for _, form := range scopedForms {
		if got, want := describedColumns(t, store, form.name+"(project = 'SC', issue = '')"), describedColumns(t, store, form.public); got != want {
			t.Errorf("events.%s's columns are %s, want events.%s's %s", form.name, got, form.public, want)
		}
		var issue string
		for _, key := range []string{"SC-1", "SC-2"} {
			issue = sameRows(t, store, telemetrytest.Reader, "SELECT *"+form.stable+" FROM events."+form.name+"(project = 'SC', issue = '"+key+"')",
				"SELECT *"+form.stable+" FROM events."+form.public+" WHERE project = 'SC' AND issue_key = '"+key+"'")
		}
		project := sameRows(t, store, telemetrytest.Reader, "SELECT *"+form.stable+" FROM events."+form.name+"(project = 'SC', issue = '')",
			"SELECT *"+form.stable+" FROM events."+form.public+" WHERE project = 'SC'")
		if strings.Count(project, "\n") <= strings.Count(issue, "\n") {
			t.Errorf("events.%s of the whole project SC gives\n%s\nno more than of SC-2 alone, so issue = '' reads one issue", form.name, project)
		}
	}
}

func keyFormsGiveTheirViewsRows(t *testing.T, store *telemetrytest.Store) {
	for _, form := range []struct{ call, public, where string }{
		{"issue_pull_requests_of(issues = 'SC-1,SC-2,SX-1')", "issue_pull_requests_public", "issue_key IN (" + scopedIssues + ")"},
		{"issue_state_spans_of(issues = 'SC-1,SC-2,SX-1')", "issue_state_spans_public", "issue_key IN (" + scopedIssues + ")"},
		{"ci_runs_of(repositories = 'acme/app,acme/shared,acme/secret')", "ci_runs_public", "repository IN ('acme/app', 'acme/shared', 'acme/secret')"},
		{"dispatch_events_of(issues = 'SC-1,SC-2,SX-1', event_ids = '')", "dispatch_events_public", "issue_key IN (" + scopedIssues + ")"},
		{"dispatch_events_of(issues = 'SC-1,SC-2,SX-1', event_ids = '9701,9704,9705,9801')", "dispatch_events_public",
			"issue_key IN (" + scopedIssues + ") AND event_id IN (9701, 9704, 9705, 9801)"},
		{"ci_runs_written_since(since = '2026-12-21 00:00:00')", "ci_runs_public", "written_at >= '2026-12-21 00:00:00'"},
		{"stage_visit_segments_of(project = 'SC', issues = 'SC-1,SC-2,SX-1')", "stage_visit_segments_public", "project = 'SC' AND issue_key IN (" + scopedIssues + ")"},
		{"stage_visit_segments_of(project = 'SC', issues = 'SC-2')", "stage_visit_segments_public", "project = 'SC' AND issue_key = 'SC-2'"},
		{"stage_visit_segments_of(project = 'SC', issues = '')", "stage_visit_segments_public", "project = 'SC'"},
	} {
		name, _, _ := strings.Cut(form.call, "(")
		if got, want := describedColumns(t, store, form.call), describedColumns(t, store, form.public); got != want {
			t.Errorf("events.%s's columns are %s, want events.%s's %s", name, got, form.public, want)
		}
		sameRows(t, store, telemetrytest.Reader, "SELECT * FROM events."+form.call, "SELECT * FROM events."+form.public+" WHERE "+form.where)
	}
	if got := store.Query(t, telemetrytest.Reader, "SELECT event_id FROM events.dispatch_events_of(issues = 'SC-1,SC-2', event_ids = '9701,9704,9705') ORDER BY event_id"); got != "9701\n9704" {
		t.Errorf("events.dispatch_events_of of events 9701, 9704 and 9705 gives %q, want 9701 and 9704: 9705 records a result on SX-9, a private project's issue", got)
	}
	if got := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.stage_visit_segments_of(project = 'SC', issues = 'SC-1')"); got != "0" {
		t.Errorf("events.stage_visit_segments_of of SC-1 gives %s rows, want none: SC-1 has a pull request of acme/shared, a private project's repository", got)
	}
	for _, none := range []string{"issue_pull_requests_of(issues = '-')", "issue_state_spans_of(issues = '-')", "ci_runs_of(repositories = '-')",
		"dispatch_events_of(issues = '-', event_ids = '')", "stage_visit_segments_of(project = 'SC', issues = '-')"} {
		if got := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events."+none); got != "0" {
			t.Errorf("events.%s gives %s rows, want none: '-' names no key", none, got)
		}
	}
}

func keyListFromAWithAlias(t *testing.T, store *telemetrytest.Store) {
	batch := func(projects string) string {
		return "WITH (SELECT groupArray((project, issue_key)) FROM (SELECT project, issue_key FROM events.issue_timeline_rows WHERE project IN (" + projects +
			") ORDER BY issue_key)) AS batch, if(empty(batch), '-', arrayStringConcat(tupleElement(batch, 2), ',')) AS batch_issues "
	}
	sameRows(t, store, telemetrytest.DispatchReader, batch("'SC', 'SX'")+"SELECT * FROM events.issue_pull_requests_of(issues = batch_issues)",
		"SELECT * FROM events.issue_pull_requests_of(issues = 'SC-1,SC-2,SX-1')")
	sameRows(t, store, telemetrytest.DispatchReader, batch("'SC', 'SX'")+"SELECT * FROM events.issue_state_spans_of(issues = batch_issues)",
		"SELECT * FROM events.issue_state_spans_of(issues = 'SC-1,SC-2,SX-1')")
	sameRows(t, store, telemetrytest.DispatchReader, batch("'SC', 'SX'")+"SELECT * FROM events.dispatch_events_of(issues = batch_issues, event_ids = '')",
		"SELECT * FROM events.dispatch_events_of(issues = 'SC-1,SC-2,SX-1', event_ids = '')")
	if got := store.Query(t, telemetrytest.DispatchReader, batch("'NONE'")+"SELECT count() FROM events.issue_pull_requests_of(issues = batch_issues)"); got != "0" {
		t.Errorf("events.issue_pull_requests_of of an empty batch gives %s rows, want none", got)
	}
	sameRows(t, store, telemetrytest.DispatchReader, batch("'SC'")+", (SELECT any(project) FROM events.issue_timeline_rows WHERE issue_key = 'SC-2') AS batch_project "+
		"SELECT * FROM events.stage_visit_segments_of(project = batch_project, issues = batch_issues)",
		"SELECT * FROM events.stage_visit_segments_of(project = 'SC', issues = 'SC-1,SC-2')")
	sameRows(t, store, telemetrytest.DispatchReader, "WITH (SELECT max(written_at) - INTERVAL 1 DAY FROM events.ci_runs WHERE repository = 'acme/app') AS batch_since "+
		"SELECT * FROM events.ci_runs_written_since(since = batch_since)",
		"SELECT * FROM events.ci_runs_written_since(since = '2026-12-21 00:00:00')")
}

func boardFormsGiveTheFigureViewsRows(t *testing.T, store *telemetrytest.Store) {
	for _, form := range []struct{ name, view, stable string }{
		{"issue_segment_figures_of", "issue_segment_figures", " REPLACE (if(open = 1, NULL, minutes) AS minutes)"},
		{"issue_stage_figures_of", "issue_stage_figures", ""},
	} {
		if got, want := describedColumns(t, store, form.name+"(project = 'SC', keys = ['SC-1'])"), describedColumns(t, store, form.view); got != want {
			t.Errorf("events.%s's columns are %s, want events.%s's %s", form.name, got, form.view, want)
		}
		sameRows(t, store, telemetrytest.DispatchReader, "SELECT *"+form.stable+" FROM events."+form.name+"(project = 'SC', keys = ['SC-1', 'SC-2'])",
			"SELECT *"+form.stable+" FROM events."+form.view+" WHERE project = 'SC' AND issue_key IN ('SC-1', 'SC-2')")
		sameRows(t, store, telemetrytest.DispatchReader, "SELECT *"+form.stable+" FROM events."+form.name+"(project = 'SX', keys = ['SX-1'])",
			"SELECT *"+form.stable+" FROM events."+form.view+" WHERE project = 'SX' AND issue_key IN ('SX-1')")
		if got := store.Query(t, telemetrytest.DispatchReader, "SELECT count() FROM events."+form.name+"(project = 'SC', keys = ['SX-1', 'FL-1'])"); got != "0" {
			t.Errorf("events.%s of project SC and the keys of other projects gives %s rows, want none", form.name, got)
		}
	}
}

func scopedFormsKeepPrivateProjectsOut(t *testing.T, store *telemetrytest.Store) {
	for _, control := range []string{
		"SELECT count() FROM events.issue_timeline_rows WHERE project = 'SX'",
		"SELECT count() FROM events.issue_facts WHERE project = 'SX'",
		"SELECT count() FROM events.dispatch_events WHERE project = 'SX'",
		"SELECT count() FROM events.ci_runs WHERE repository IN ('acme/secret', 'acme/shared')",
		"SELECT count() FROM events.stored_visit_segments WHERE project = 'SX'",
	} {
		if count(t, store, control) == 0 {
			t.Fatalf("control: %s gives no row, so a private project has nothing to keep out", control)
		}
	}
	var reads []string
	for _, form := range scopedForms {
		reads = append(reads, form.name+"(project = 'SX', issue = '')", form.name+"(project = 'SX', issue = 'SX-1')")
	}
	reads = append(reads, "issue_pull_requests_of(issues = 'SX-1')", "issue_state_spans_of(issues = 'SX-1')",
		"ci_runs_of(repositories = 'acme/secret,acme/shared')", "dispatch_events_of(issues = 'SX-1', event_ids = '')",
		"dispatch_events_of(issues = 'SC-1', event_ids = '9705')", "stage_visit_segments_of(project = 'SX', issues = '')",
		"stage_visit_segments_of(project = 'SX', issues = 'SX-1')",
		"ci_runs_written_since(since = '2000-01-01 00:00:00') WHERE repository IN ('acme/secret', 'acme/shared')")
	for _, read := range reads {
		for _, login := range []telemetry.Login{telemetrytest.Reader, telemetrytest.DispatchReader} {
			if got := store.Query(t, login, "SELECT count() FROM events."+read); got != "0" {
				t.Errorf("events.%s as %s gives %s rows, want none of a private project", read, login.User, got)
			}
		}
	}
}

func scopedFormsReadByKey(t *testing.T, store *telemetrytest.Store) {
	for _, read := range []struct {
		login         telemetry.Login
		scoped, whole string
		fill          int
	}{
		{telemetrytest.Reader, "issue_timeline_scoped(project = 'SC', issue = 'SC-1')", "issue_timeline_public", scopedFill},
		{telemetrytest.Reader, "issue_intervals_scoped(project = 'SC', issue = 'SC-1')", "issue_intervals_public", scopedFill},
		{telemetrytest.Reader, "issue_state_spans_scoped(project = 'SC', issue = 'SC-1')", "issue_state_spans_public", scopedFill},
		{telemetrytest.Reader, "issue_pull_requests_scoped(project = 'SC', issue = 'SC-1')", "issue_pull_requests_public", scopedFill},
		{telemetrytest.Reader, "stage_visits_scoped(project = 'SC', issue = 'SC-1')", "stage_visits_public", scopedFill},
		{telemetrytest.Reader, "issue_timeline_scoped(project = 'SC', issue = '')", "issue_timeline_public", scopedFill},
		{telemetrytest.Reader, "issue_lives_scoped(project = 'SC', issue = 'SC-1')", "issue_lives_public", scopedFlatFill},
		{telemetrytest.Reader, "issue_lives_scoped(project = 'SC', issue = '')", "issue_lives_public", scopedFlatFill},
		{telemetrytest.Reader, "issue_pull_requests_of(issues = 'SC-1,SC-2')", "issue_pull_requests_public", scopedFill},
		{telemetrytest.Reader, "issue_state_spans_of(issues = 'SC-1,SC-2')", "issue_state_spans_public", scopedFill},
		{telemetrytest.Reader, "ci_runs_of(repositories = 'acme/app')", "ci_runs_public", scopedFlatFill},
		{telemetrytest.Reader, "dispatch_events_of(issues = 'SC-1,SC-2', event_ids = '')", "dispatch_events_public", scopedFlatFill},
		{telemetrytest.Reader, "ci_runs_written_since(since = '2026-12-21 00:00:00')", "ci_runs_public", scopedFlatFill},
		{telemetrytest.Reader, "stage_visit_segments_of(project = 'SC', issues = 'SC-2')", "stage_visit_segments_public", scopedFill},
		{telemetrytest.Reader, "stage_visit_segments_of(project = 'SC', issues = '')", "stage_visit_segments_public", scopedFill},
		{telemetrytest.DispatchReader, "issue_segment_figures_of(project = 'SC', keys = ['SC-1'])", "issue_segment_figures", scopedFill},
		{telemetrytest.DispatchReader, "issue_stage_figures_of(project = 'SC', keys = ['SC-1'])", "issue_stage_figures", scopedFill},
	} {
		scoped, whole := rowsRead(t, store, read.login, "SELECT * FROM events."+read.scoped), rowsRead(t, store, read.login, "SELECT * FROM events."+read.whole)
		if whole < read.fill {
			t.Errorf("control: the whole of events.%s as %s read %d rows, fewer than the %d filler rows under it, so the check proves nothing", read.whole, read.login.User, whole, read.fill)
		}
		if scoped*4 > whole {
			t.Errorf("events.%s as %s read %d rows, not by the sort key: the whole of events.%s read %d", read.scoped, read.login.User, scoped, read.whole, whole)
		}
	}
}

func viewBody(statement string) string {
	var lines []string
	for line := range strings.Lines(statement) {
		code, _, _ := strings.Cut(line, "--")
		lines = append(lines, code)
	}
	text := strings.Join(strings.Fields(strings.Join(lines, " ")), " ")
	if at := strings.Index(text, "DEFINER = CURRENT_USER"); at >= 0 {
		return text[at:]
	}
	return text
}

func TestEachCopiedScopedFormIsItsViewWithTheScopeAdded(t *testing.T) {
	t.Parallel()
	const (
		scope  = "project = {project:String} AND ({issue:String} = '' OR issue_key = {issue:String}) AND "
		issues = "(project, issue_key) IN (SELECT splitByChar('-', k)[1], k FROM (SELECT arrayJoin(splitByChar(',', {issues:String})) AS k)) AND "
	)
	for _, form := range []struct{ name, view, scope string }{
		{"stage_visits_scoped", "stage_visits_public", scope},
		{"issue_state_spans_scoped", "issue_state_spans_public", scope},
		{"issue_pull_requests_scoped", "issue_pull_requests_public", scope},
		{"issue_lives_scoped", "issue_lives", " AND " + strings.TrimSuffix(scope, " AND ") + " AND project IN (SELECT project_key FROM events.public_projects)"},
		{"issue_pull_requests_of", "issue_pull_requests_public", issues},
		{"issue_state_spans_of", "issue_state_spans_public", issues},
		{"ci_runs_of", "ci_runs_public", "repository IN (SELECT arrayJoin(splitByChar(',', {repositories:String}))) AND "},
		{"dispatch_events_of", "dispatch_events_public",
			issues + "({event_ids:String} = '' OR event_id IN (SELECT toUInt64OrZero(arrayJoin(splitByChar(',', {event_ids:String}))))) AND "},
		{"ci_runs_written_since", "ci_runs_public", "written_at >= {since:DateTime64(3, 'UTC')} AND "},
		{"stage_visit_segments_of", "stage_visit_segments_public",
			"project = {project:String} AND ({issues:String} = '' OR issue_key IN (SELECT arrayJoin(splitByChar(',', {issues:String})))) AND "},
	} {
		got := viewBody(migrationStatement(t, "20261225030000_scoped_interfaces.up.sql", "events."+form.name+"\nDEFINER"))
		if !strings.Contains(got, form.scope) {
			t.Errorf("events.%s holds no scope %q:\n%s", form.name, form.scope, got)
			continue
		}
		got = strings.Replace(got, form.scope, "", 1)
		if want := viewBody(timelineStatement(t, "events."+form.view+"\nDEFINER")); got != want {
			t.Errorf("events.%s less its scope is\n%s\nwant the newest events.%s, %s:\n%s", form.name, got, form.view, newestMigrationHolding(t, "events."+form.view+"\nDEFINER"), want)
		}
	}
}
