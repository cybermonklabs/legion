package telemetry_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	freshnessView   = "issue_timeline_freshness_scoped"
	freshProject    = "TF"
	freshPrivate    = "TP"
	freshFiller     = "FL"
	freshStoredFill = 40000
	freshChangeFill = 100000
	freshnessRule   = "changed_at > computed_at - INTERVAL 10 SECOND"
	freshnessPublic = "\n        AND project IN (SELECT project_key FROM events.public_projects)"
	freshnessScope  = "project = {project:String} AND ({issue:String} = '' OR issue_key = {issue:String})"
)

var freshIssues = []struct {
	key             string
	stored, changed []time.Duration
	stale           string
}{
	{"TF-1", []time.Duration{time.Minute}, []time.Duration{0}, "0"},
	{"TF-2", []time.Duration{time.Minute}, []time.Duration{0, 5 * time.Minute, 2 * time.Minute}, "1"},
	{"TF-3", nil, []time.Duration{0, time.Minute}, "1"},
	{"TF-4", []time.Duration{time.Minute}, []time.Duration{50*time.Second + time.Millisecond}, "1"},
	{"TF-5", []time.Duration{time.Minute}, []time.Duration{50 * time.Second}, "0"},
	{"TF-6", []time.Duration{time.Minute}, nil, "0"},
	{"TF-7", []time.Duration{time.Minute, 10 * time.Minute}, []time.Duration{5 * time.Minute}, "0"},
	{"TP-1", []time.Duration{time.Minute}, []time.Duration{5 * time.Minute}, "1"},
	{"TP-2", nil, []time.Duration{0}, "1"},
}

func freshnessStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.MigrateSchema(t)
	store.GrantReaders(t)
	holdTimelineRefreshes(t, store)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: freshProject, Visibility: model.ProjectPublic, EventID: 1},
		{Project: freshPrivate, Visibility: model.ProjectPrivate, EventID: 1},
		{Project: freshFiller, Visibility: model.ProjectPublic, EventID: 1},
	}); err != nil {
		t.Fatalf("store the projects' snapshot: %v", err)
	}
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	moment := func(after time.Duration) string {
		return "'" + base.Add(after).Format("2006-01-02 15:04:05.000") + "'"
	}
	exec := func(statement string) {
		t.Helper()
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, issue := range freshIssues {
		project, _, _ := strings.Cut(issue.key, "-")
		for _, computed := range issue.stored {
			exec(fmt.Sprintf("INSERT INTO events.issue_timeline_rows (project, issue_key, through, computed_at) VALUES ('%s', '%s', (%s, '', ''), %s)",
				project, issue.key, moment(computed-10*time.Second), moment(computed)))
		}
		for _, changed := range issue.changed {
			exec(fmt.Sprintf("INSERT INTO events.timeline_changes (changed_at, project, issue_key) VALUES (%s, '%s', '%s')", moment(changed), project, issue.key))
		}
	}
	exec(fmt.Sprintf("INSERT INTO events.issue_timeline_rows (project, issue_key, through, computed_at) "+
		"SELECT '%[1]s', concat('%[1]s-', toString(number)), (%[2]s, '%[1]s', '%[1]s-1'), %[3]s FROM numbers(%[4]d)",
		freshFiller, moment(20*time.Minute), moment(21*time.Minute), freshStoredFill))
	exec(fmt.Sprintf("INSERT INTO events.timeline_changes (changed_at, project, issue_key) "+
		"SELECT toDateTime64(%[2]s, 3, 'UTC') + toIntervalMillisecond(number), '%[1]s', concat('%[1]s-', toString(number)) FROM numbers(%[3]d)",
		freshFiller, moment(0), freshChangeFill))
	return store
}

func freshnessWith(t *testing.T, store *telemetrytest.Store, name, old, replacement string) string {
	t.Helper()
	statement := timelineStatement(t, "VIEW events."+freshnessView+"\n")
	changed := strings.ReplaceAll(statement, old, replacement)
	if changed == statement {
		t.Fatalf("control: events.%s's statement holds no %q to change", freshnessView, old)
	}
	if err := store.Client(telemetrytest.Schema).Exec(t.Context(), strings.Replace(changed, freshnessView, name, 1)); err != nil {
		t.Fatalf("control: make events.%s: %v", name, err)
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "GRANT SELECT ON events."+name+" TO legion_reader"); err != nil {
		t.Fatalf("control: grant events.%s: %v", name, err)
	}
	return name
}

func freshnessOf(view, project, issue string) string {
	return "events." + view + "(project = '" + project + "', issue = '" + issue + "')"
}

func TestTheFreshnessOfEachStoredTimeline(t *testing.T) {
	store := freshnessStore(t)
	for _, check := range []struct {
		name     string
		problems func(*testing.T, *telemetrytest.Store, string) []string
		controls []struct{ name, old, replacement string }
	}{
		{"TestEachIssuesTimesAndStalenessAreTheTablesAndTheRefreshsRule", freshnessParityProblems, []struct{ name, old, replacement string }{
			{"freshness_no_margin", "INTERVAL 10 SECOND", "INTERVAL 0 SECOND"},
			{"freshness_unstored_is_current", "computed_at IS NULL", "0"},
			{"freshness_oldest_change", "NULL, max(changed_at)", "NULL, min(changed_at)"},
		}},
		{"TestNoIssueOfAPrivateProjectAppears", freshnessPrivacyProblems, []struct{ name, old, replacement string }{
			{"freshness_every_project", freshnessPublic, ""},
		}},
		{"TestOneIssueIsReadByTheSortKeys", freshnessKeyProblems, []struct{ name, old, replacement string }{
			{"freshness_unkeyed_scope", freshnessScope, "concat(project, '') = {project:String} AND ({issue:String} = '' OR concat(issue_key, '') = {issue:String})"},
		}},
		{"TestTheRefreshsMarkIsTheGreatestThrough", freshnessMarkProblems, []struct{ name, old, replacement string }{
			{"freshness_first_mark", "max(through)", "min(through)"},
		}},
	} {
		t.Run(check.name, func(t *testing.T) {
			for _, problem := range check.problems(t, store, freshnessView) {
				t.Error(problem)
			}
			for _, control := range check.controls {
				problems := check.problems(t, store, freshnessWith(t, store, control.name, control.old, control.replacement))
				if len(problems) == 0 {
					t.Errorf("control: with %q for %q in the view, the check finds no problem, so it cannot fail", control.replacement, control.old)
					continue
				}
				t.Logf("control %s: the check finds %d problems, the first: %s", control.name, len(problems), problems[0])
			}
		})
	}
	t.Run("TestAMergeThatDropsExpiredChangesDropsThemFromTheProjection", func(t *testing.T) {
		expiredChangesLeaveTheProjection(t, store)
	})
	t.Run("TestControlWithoutTheProjectionOneIssueReadsTheWholeLog", func(t *testing.T) {
		if err := store.Client(telemetrytest.Schema).Exec(t.Context(), "ALTER TABLE events.timeline_changes DROP PROJECTION newest_by_issue SETTINGS mutations_sync = 2"); err != nil {
			t.Fatal(err)
		}
		if problems := freshnessKeyProblems(t, store, freshnessView); len(problems) != 2 {
			t.Errorf("control: without events.timeline_changes' projection, the check of the reads by key finds %q, want a problem for each issue", problems)
		}
		for _, problem := range freshnessParityProblems(t, store, freshnessView) {
			t.Errorf("without the projection: %s", problem)
		}
	})
}

func expiredChangesLeaveTheProjection(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	const expiring = "now64(3, 'UTC') - INTERVAL 30 DAY + INTERVAL 3 SECOND"
	if err := admin.Exec(t.Context(), "INSERT INTO events.timeline_changes (changed_at, project, issue_key) SELECT "+expiring+", 'TE', 'TE-1' UNION ALL SELECT "+
		expiring+", 'TE', 'TE-2' UNION ALL SELECT now64(3, 'UTC') - INTERVAL 1 HOUR, 'TE', 'TE-2'"); err != nil {
		t.Fatal(err)
	}
	issues := func(settings string) string {
		return store.Query(t, telemetrytest.Admin, "SELECT project, issue_key, max(changed_at) FROM events.timeline_changes WHERE issue_key IN ('TE-1', 'TE-2') "+
			"GROUP BY project, issue_key ORDER BY issue_key"+settings)
	}
	if got := issues(""); strings.Count(got, "\n") != 1 {
		t.Fatalf("control: before the merge the projection gives %q, want TE-1 and TE-2", got)
	}
	testwait.Until(t, "the two old changes to pass the log's 30 days", func() (string, bool) {
		got := store.Query(t, telemetrytest.Admin, "SELECT now() > max(toDateTime(changed_at)) + INTERVAL 30 DAY FROM events.timeline_changes WHERE issue_key = 'TE-1'")
		return got, got == "1"
	})
	if err := admin.Exec(t.Context(), "OPTIMIZE TABLE events.timeline_changes FINAL SETTINGS alter_sync = 2"); err != nil {
		t.Fatal(err)
	}
	if got := store.Query(t, telemetrytest.Admin, "SELECT issue_key, count() FROM events.timeline_changes WHERE issue_key IN ('TE-1', 'TE-2') GROUP BY issue_key SETTINGS optimize_use_projections = 0"); got != "TE-2\t1" {
		t.Errorf("after the merge the log holds %q of TE-1 and TE-2, want TE-2's change of an hour ago alone", got)
	}
	if got, want := issues(""), issues(" SETTINGS optimize_use_projections = 0"); got != want || strings.Contains(got, "TE-1") {
		t.Errorf("after the merge the projection gives %q, want the log's own %q and no TE-1", got, want)
	}
}

func freshnessParityProblems(t *testing.T, store *telemetrytest.Store, view string) []string {
	t.Helper()
	var problems, project []string
	for _, issue := range freshIssues {
		if !strings.HasPrefix(issue.key, freshProject+"-") {
			continue
		}
		where := " WHERE project = '" + freshProject + "' AND issue_key = '" + issue.key + "'"
		computed := store.Query(t, telemetrytest.Admin, "SELECT if(count() = 0, NULL, max(computed_at)) FROM events.issue_timeline_rows"+where)
		changed := store.Query(t, telemetrytest.Admin, "SELECT if(count() = 0, NULL, max(changed_at)) FROM events.timeline_changes"+where+" SETTINGS optimize_use_projections = 0")
		stale := store.Query(t, telemetrytest.Admin, "SELECT count() > 0 FROM events.timeline_changes"+where+
			" AND changed_at > (SELECT max(computed_at) FROM events.issue_timeline_rows"+where+") - INTERVAL 10 SECOND")
		if stale != issue.stale {
			t.Fatalf("the refresh's rule over the tables gives %s stale %s, want %s, so the fixture is not the case it stands for", issue.key, stale, issue.stale)
		}
		want := strings.Join([]string{freshProject, issue.key, computed, changed, stale}, "\t")
		if got := store.Query(t, telemetrytest.Reader, "SELECT * EXCEPT (refresh_mark_at) FROM "+freshnessOf(view, freshProject, issue.key)); got != want {
			problems = append(problems, fmt.Sprintf("events.%s of %s gives %q, want %q", view, issue.key, got, want))
		}
		project = append(project, want)
	}
	if got, want := store.Query(t, telemetrytest.Reader, "SELECT * EXCEPT (refresh_mark_at) FROM "+freshnessOf(view, freshProject, "")+" ORDER BY issue_key"),
		strings.Join(project, "\n"); got != want {
		problems = append(problems, fmt.Sprintf("events.%s of the whole project %s gives\n%s\nwant\n%s", view, freshProject, got, want))
	}
	return problems
}

func freshnessPrivacyProblems(t *testing.T, store *telemetrytest.Store, view string) []string {
	t.Helper()
	var problems []string
	for _, issue := range []string{"", "TP-1", "TP-2"} {
		if got := store.Query(t, telemetrytest.Reader, "SELECT groupArray(issue_key) FROM "+freshnessOf(view, freshPrivate, issue)); got != "[]" {
			problems = append(problems, fmt.Sprintf("events.%s of private project %s, issue %q, gives %s, want no issue", view, freshPrivate, issue, got))
		}
	}
	return problems
}

func freshnessKeyProblems(t *testing.T, store *telemetrytest.Store, view string) []string {
	t.Helper()
	whole := freshnessRowsRead(t, store, freshnessOf(view, freshFiller, ""))
	if whole < freshStoredFill+freshChangeFill {
		t.Fatalf("control: events.%s of the whole project %s read %d rows, fewer than its %d stored rows and changes, so the check proves nothing",
			view, freshFiller, whole, freshStoredFill+freshChangeFill)
	}
	var problems []string
	for _, issue := range []string{"TF-1", "FL-500"} {
		project, _, _ := strings.Cut(issue, "-")
		one := freshnessRowsRead(t, store, freshnessOf(view, project, issue))
		t.Logf("events.%s of %s read %d rows, of the whole project %s %d", view, issue, one, freshFiller, whole)
		if one*10 > whole {
			problems = append(problems, fmt.Sprintf("events.%s of %s read %d rows, not by the sort keys: the whole project %s read %d", view, issue, one, freshFiller, whole))
		}
	}
	return problems
}

func freshnessRowsRead(t *testing.T, store *telemetrytest.Store, from string) int {
	t.Helper()
	comment := "freshness-" + uuid.NewString()
	if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT * FROM "+from+" SETTINGS log_comment = '"+comment+"' FORMAT Null"); err != nil {
		t.Fatalf("%s: %v", from, err)
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	return count(t, store, "SELECT read_rows FROM system.query_log WHERE log_comment = '"+comment+"' AND type = 'QueryFinish' AND is_initial_query")
}

func freshnessMarkProblems(t *testing.T, store *telemetrytest.Store, view string) []string {
	t.Helper()
	want := store.Query(t, telemetrytest.Admin, "SELECT max(through).1 FROM events.issue_timeline_rows")
	var problems []string
	for _, project := range []string{freshProject, freshFiller} {
		if got := store.Query(t, telemetrytest.Reader, "SELECT DISTINCT refresh_mark_at FROM "+freshnessOf(view, project, "")); got != want {
			problems = append(problems, fmt.Sprintf("events.%s of project %s gives the mark %q on its rows, want the greatest through's time %s", view, project, got, want))
		}
	}
	return problems
}

func TestTheFreshnessViewHoldsTheRefreshsRule(t *testing.T) {
	t.Parallel()
	refresh := timelineStatement(t, "events."+timelineRefresh+" MODIFY QUERY")
	if !strings.Contains(refresh, "c.changed_at > s.computed_at - INTERVAL 10 SECOND") {
		t.Errorf("the newest events.%s, %s, holds another staleness rule than events.%s:\n%s", timelineRefresh,
			newestMigrationHolding(t, "events."+timelineRefresh+" MODIFY QUERY"), freshnessView, refresh)
	}
	if view := timelineStatement(t, "VIEW events."+freshnessView+"\n"); !strings.Contains(view, freshnessRule) {
		t.Errorf("events.%s does not hold the refresh's rule %q:\n%s", freshnessView, freshnessRule, view)
	}
}
