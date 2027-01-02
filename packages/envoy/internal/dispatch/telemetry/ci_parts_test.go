package telemetry_test

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const (
	ciPartsMigration = "20270102132019_issue_ci_rows_in_parts.up.sql"
	ciPartsRefresh   = "issue_ci_parts_refresh"
)

var (
	ciRunBudget      = regexp.MustCompile(`toUInt64\(\d+\) AS run_budget`)
	ciPublishCeiling = regexp.MustCompile(`toUInt64\(\d+\) AS publish_ceiling`)
)

// ciParts drives the CI refresh and the parts refresh of one store with the statements of
// ciPartsMigration: each issue's CI goes in through the delivery tables, and the budgets and the
// ceiling are cut for the case. They stay cut after it: each case runs alone in its target, and a
// later telemetrytest.Start of the target's binary restores its prebuilt store or makes a new one.
type ciParts struct {
	t         *testing.T
	store     *telemetrytest.Store
	main      string // the CI refresh's MODIFY QUERY statement
	parts     string // the parts refresh's query
	due       string // the CI due refresh's MODIFY QUERY statement
	stateView string // the CREATE statement of events.issue_ci_parts_state
	issues    []string
}

// newCIParts takes the migrated store for a case that refreshes views, and no other refreshable view.
// On a store whose server holds its refreshable views (telemetrytest.Store.HoldsViews), as the CI
// parts targets' does, every other view stays held and the case's first refresh of each of views
// starts it; on another store it holds the timeline refreshes. The case reads as the admin login
// alone, so it starts no reader.
func newCIParts(t *testing.T, views ...string) *ciParts {
	t.Helper()
	start := time.Now()
	defer func() { t.Logf("took the store and held its refreshes in %.1f s", time.Since(start).Seconds()) }()
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.MigrateSchema(t)
	if !store.HoldsViews() {
		holdTimelineRefreshes(t, store)
	}
	needViews(t, store, views...)
	text, err := telemetry.SchemaFiles.ReadFile("schema/" + ciPartsMigration)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := telemetry.Statements(string(text))
	if err != nil {
		t.Fatal(err)
	}
	c := &ciParts{t: t, store: store}
	const partsHead = "CREATE MATERIALIZED VIEW IF NOT EXISTS events.issue_ci_parts_refresh\n"
	for _, statement := range statements {
		code := withoutLeadingComments(statement)
		switch {
		case strings.HasPrefix(code, "ALTER TABLE events.issue_ci_rows_refresh MODIFY QUERY\n"):
			c.main = statement
		case strings.HasPrefix(code, partsHead):
			_, query, found := strings.Cut(statement, "SECURITY DEFINER AS\n")
			if !found {
				t.Fatalf("control: %s's parts refresh has no query", ciPartsMigration)
			}
			c.parts = "ALTER TABLE events.issue_ci_parts_refresh MODIFY QUERY\n" + query
		case strings.HasPrefix(code, "CREATE OR REPLACE VIEW events.issue_ci_parts_state\n"):
			c.stateView = statement
		case strings.HasPrefix(code, "ALTER TABLE events.timeline_changes_ci_due MODIFY QUERY\n"):
			c.due = statement
		}
	}
	budgets := map[string][]string{}
	for what, statement := range map[string]string{"the CI refresh's query": c.main, "the parts refresh's query": c.parts,
		"the CI due refresh's query": c.due} {
		found := ciRunBudget.FindAllString(statement, -1)
		if len(found) != 1 {
			t.Fatalf("control: %s in %s names its budget %d times, want once", what, ciPartsMigration, len(found))
		}
		budgets[found[0]] = append(budgets[found[0]], what)
	}
	if len(budgets) != 1 {
		t.Fatalf("control: the three refreshes of %s name %d budgets, want one: %v", ciPartsMigration, len(budgets), budgets)
	}
	if n := len(ciPublishCeiling.FindAllString(c.stateView, -1)); n != 1 {
		t.Fatalf("control: events.issue_ci_parts_state in %s names its ceiling %d times, want once", ciPartsMigration, n)
	}
	return c
}

// withoutLeadingComments is statement from its first line that is not a comment line:
// telemetry.Statements keeps the comment lines before a statement's code.
func withoutLeadingComments(statement string) string {
	for strings.HasPrefix(statement, "--") {
		_, rest, found := strings.Cut(statement, "\n")
		if !found {
			return ""
		}
		statement = strings.TrimLeft(rest, " \t\r\n")
	}
	return statement
}

// refresh runs one refresh of view (refreshView) and logs how long it took.
func (c *ciParts) refresh(view string) {
	c.t.Helper()
	start := time.Now()
	refreshView(c.t, c.store, view)
	c.t.Logf("events.%s ran in %.1f s", view, time.Since(start).Seconds())
}

func (c *ciParts) refreshCI() {
	c.t.Helper()
	c.refresh(ciRefresh)
}

func (c *ciParts) refreshParts() {
	c.t.Helper()
	c.refresh(ciPartsRefresh)
}

func (c *ciParts) exec(what, statement string) {
	c.t.Helper()
	if err := c.store.Client(telemetrytest.Admin).Exec(c.t.Context(), statement); err != nil {
		c.t.Fatalf("%s: %v", what, err)
	}
}

func (c *ciParts) query(query string) string {
	c.t.Helper()
	return c.store.Query(c.t, telemetrytest.Admin, query)
}

// budget gives each of views, the CI refresh, the parts refresh or the CI due refresh, a budget of rows.
func (c *ciParts) budget(rows int, views ...string) {
	c.t.Helper()
	start := time.Now()
	defer func() {
		c.t.Logf("gave %s a budget of %d in %.1f s", strings.Join(views, " and "), rows, time.Since(start).Seconds())
	}()
	for _, view := range views {
		statement := map[string]string{ciRefresh: c.main, ciPartsRefresh: c.parts, ciDue: c.due}[view]
		if statement == "" {
			c.t.Fatalf("events.%s has no budget to cut", view)
		}
		if err := c.store.Client(telemetrytest.Schema).Exec(c.t.Context(), ciRunBudget.ReplaceAllString(statement, fmt.Sprintf("toUInt64(%d) AS run_budget", rows))); err != nil {
			c.t.Fatalf("give events.%s a budget of %d: %v", view, rows, err)
		}
	}
}

// ceiling gives events.issue_ci_parts_state a publish ceiling of rows.
func (c *ciParts) ceiling(rows int) {
	c.t.Helper()
	statement := ciPublishCeiling.ReplaceAllString(c.stateView, fmt.Sprintf("toUInt64(%d) AS publish_ceiling", rows))
	if err := c.store.Client(telemetrytest.Schema).Exec(c.t.Context(), statement); err != nil {
		c.t.Fatalf("give the parts a publish ceiling of %d: %v", rows, err)
	}
}

// restore gives back statement, one of the migration's that the case changed, for a control that
// reads the refreshes as the migration made them.
func (c *ciParts) restore(statement string) {
	c.t.Helper()
	if err := c.store.Client(telemetrytest.Schema).Exec(c.t.Context(), statement); err != nil {
		c.t.Fatalf("give back the migration's statement: %v", err)
	}
}

// lateJob delivers job id on head head of <project>-<n>, received now. The job ran from 15:00 to
// 15:10 on 10 December, after every other job of the issue, so its claim is an interval of its own.
func (c *ciParts) lateJob(project string, n, head, id int) {
	c.t.Helper()
	c.exec("a late job", fmt.Sprintf("INSERT INTO events.ci_jobs_by_head (repository, head_sha, job_id, run_id, run_attempt, action_rank, status, "+
		"conclusion, name, created_at, started_at, completed_at, received_at) VALUES ('acme/%s', '%s', %d, %d, 1, 4, 'completed', "+
		"'success', 'late', '2026-12-10 15:00:00', '2026-12-10 15:02:00', '2026-12-10 15:10:00', now64(3))",
		strings.ToLower(project), headSHA(project, n, head), id, id))
}

// headInDonePart is the head, of the heads of <project>-<n>, in the one part with CI rows that the
// parts refresh has computed of the issue.
func (c *ciParts) headInDonePart(project string, n, heads int) int {
	c.t.Helper()
	issue := fmt.Sprintf("%s-%d", project, n)
	done := strings.Split(c.query("SELECT uniqExact(part), any(part), any(part_count) FROM events.issue_ci_parts WHERE issue_key = '"+issue+"' AND weight > 0"), "\t")
	if len(done) != 3 || done[0] != "1" {
		c.t.Fatalf("the parts refresh computed %q of %s (parts with CI rows, one of them, its part count), want one part", done, issue)
	}
	for head := range heads {
		if c.query(fmt.Sprintf("SELECT cityHash64('acme/%s', '%s') %% %s", strings.ToLower(project), headSHA(project, n, head), done[2])) == done[1] {
			return head
		}
	}
	c.t.Fatalf("no head of %s is in its part done, %s of %s", issue, done[1], done[2])
	return 0
}

// computedAt is when the CI refresh last stored a row of the issue.
func (c *ciParts) computedAt(issue string) string {
	c.t.Helper()
	return c.query("SELECT toString(max(computed_at)) FROM events.issue_ci_rows WHERE issue_key = '" + issue + "'")
}

// jobs is the job count of the issue's stored CI row.
func (c *ciParts) jobs(issue string) string {
	c.t.Helper()
	return c.query("SELECT ci_total[1].job_count FROM events.issue_ci_rows FINAL WHERE issue_key = '" + issue + "'")
}

// claims is the ci_claims of the issue's stored CI row.
func (c *ciParts) claims(issue string) string {
	c.t.Helper()
	return c.query("SELECT toString(ci_claims) FROM events.issue_ci_rows FINAL WHERE issue_key = '" + issue + "'")
}

// ciClaimsWithLateJob is the union of the claims of an issue of two heads of hours 1 and 2 (ciHead)
// and a late job (lateJob), as the store's TabSeparated answer escapes each quote (\').
const ciClaimsWithLateJob = `[(\'2026-12-10 10:01:00.000\',\'2026-12-10 10:05:00.000\'),(\'2026-12-10 11:01:00.000\',\'2026-12-10 11:05:00.000\'),` +
	`(\'2026-12-10 15:00:00.000\',\'2026-12-10 15:10:00.000\')]`

// ciHead is a head of an issue's pull request: its jobs, completed, of one workflow run, all in the
// hour 09:00 + hour on 10 December, each queued at :01, started at :02 and completed at :05, so the
// head's claims make one interval, :01 to :05; shared is a job id delivered on this head beside its own.
type ciHead struct {
	jobs, hour int
	shared     uint64
}

func headSHA(project string, issue, head int) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("%s-%d-%d", project, issue, head)))
	return hex.EncodeToString(sum[:])
}

// issue makes <project>-<n> one pull request (number 700 + n) of acme/<project> on heads. The CI and
// the heads go in before the credit, so the inserts' own marks name no issue, and mark alone does.
func (c *ciParts) issue(project string, n int, heads ...ciHead) {
	c.t.Helper()
	repo, number := c.pullRequest(project, n, heads...)
	c.exec("a credit", fmt.Sprintf("INSERT INTO events.pull_request_credit_events (project, event_id, issued_at, repo, number, to_issue, written_at) "+
		"VALUES ('%s', %d, '2026-12-10 09:00:00', '%s', %d, '%s-%d', now64(3))", project, 9100+n, repo, number, project, n))
	c.issues = append(c.issues, fmt.Sprintf("%s-%d", project, n))
}

// pullRequest makes pull request 700 + n of acme/<project> on heads, credited to no issue, and gives
// its repository and number.
func (c *ciParts) pullRequest(project string, n int, heads ...ciHead) (string, int) {
	c.t.Helper()
	repo, number := "acme/"+strings.ToLower(project), 700+n
	for h, head := range heads {
		sha, at := headSHA(project, n, h), fmt.Sprintf("2026-12-10 %02d:", 9+head.hour)
		c.exec("a head", fmt.Sprintf("INSERT INTO events.pull_request_head_events (repository, number, fact_key, head_sha, received_at) "+
			"VALUES ('%s', %d, 'github.%s-%d-%d', '%s', '%s00:00')", repo, number, project, n, h, sha, at))
		jobs := fmt.Sprintf("SELECT cityHash64('%s', %d, %d, number) AS job_id FROM numbers(%d)", project, n, h, head.jobs)
		if head.shared != 0 {
			jobs += fmt.Sprintf(" UNION ALL SELECT toUInt64(%d)", head.shared)
		}
		run := fmt.Sprintf("cityHash64('%s', %d, %d) %% 1000000000", project, n, h)
		c.exec("a head's jobs", fmt.Sprintf("INSERT INTO events.ci_jobs_by_head (repository, head_sha, job_id, run_id, run_attempt, action_rank, "+
			"status, conclusion, name, created_at, started_at, completed_at, received_at) SELECT '%s', '%s', job_id, %s, 1, 4, 'completed', "+
			"'success', 'build', '%[4]s01:00', '%[4]s02:00', '%[4]s05:00', '%[4]s05:00' FROM (%s)", repo, sha, run, at, jobs))
		c.exec("a head's run", fmt.Sprintf("INSERT INTO events.ci_runs_by_head (repository, head_sha, run_id, run_attempt, action_rank, status, "+
			"conclusion, name, created_at, run_started_at, updated_at, received_at) VALUES ('%s', '%s', %s, 1, 3, 'completed', 'success', "+
			"'CI', '%[4]s01:00', '%[4]s01:30', '%[4]s06:00', '%[4]s06:00')", repo, sha, run, at))
	}
	return repo, number
}

// credit credits pull request number of acme/<project> to issue, or to none where issue is "", issued
// now (event id's last three digits in milliseconds after it), so it replaces each earlier credit.
func (c *ciParts) credit(project string, number int, issue string, eventID int) {
	c.t.Helper()
	c.exec("a credit", fmt.Sprintf("INSERT INTO events.pull_request_credit_events (project, event_id, issued_at, repo, number, to_issue, written_at) "+
		"VALUES ('%s', %d, now64(3, 'UTC') + toIntervalMillisecond(%d), 'acme/%s', %d, '%s', now64(3))",
		project, eventID, eventID%1000, strings.ToLower(project), number, issue))
}

// openJob delivers job id on head head of <project>-<n>, in progress since an hour ago, in run run.
// With runRow the run is in progress too, so the job is still running and its due is 6 hours after
// its start; with none the run has no row, as a run whose deliveries were too large to store.
func (c *ciParts) openJob(project string, n, head, id int, run uint64, runRow bool) {
	c.t.Helper()
	repo, sha := "acme/"+strings.ToLower(project), headSHA(project, n, head)
	if runRow {
		c.exec("an open run", fmt.Sprintf("INSERT INTO events.ci_runs_by_head (repository, head_sha, run_id, run_attempt, action_rank, status, "+
			"conclusion, name, created_at, run_started_at, updated_at, received_at) VALUES ('%s', '%s', %d, 1, 2, 'in_progress', '', 'CI open', "+
			"now64(3) - INTERVAL 62 MINUTE, now64(3) - INTERVAL 61 MINUTE, now64(3) - INTERVAL 61 MINUTE, now64(3) - INTERVAL 61 MINUTE)", repo, sha, run))
	}
	c.exec("an open job", fmt.Sprintf("INSERT INTO events.ci_jobs_by_head (repository, head_sha, job_id, run_id, run_attempt, action_rank, status, "+
		"conclusion, name, created_at, started_at, completed_at, received_at) VALUES ('%s', '%s', %d, %d, 1, 3, 'in_progress', '', 'open', "+
		"now64(3) - INTERVAL 61 MINUTE, now64(3) - INTERVAL 60 MINUTE, NULL, now64(3) - INTERVAL 60 MINUTE)", repo, sha, id, run))
}

// passDue moves the clock past the due of the issue's part computations (parts) and of its stored CI
// rows (rows): each due becomes a second ago, in place, with computed_at kept, as time passing leaves them.
func (c *ciParts) passDue(issue string, parts, rows bool) {
	c.t.Helper()
	at := c.query("SELECT toString(now64(3, 'UTC') - INTERVAL 1 SECOND)")
	if parts {
		c.exec("the parts' due passes", fmt.Sprintf("ALTER TABLE events.issue_ci_parts UPDATE due = toDateTime64('%s', 3, 'UTC') "+
			"WHERE issue_key = '%s' AND due IS NOT NULL SETTINGS mutations_sync = 2", at, issue))
	}
	if rows {
		c.exec("the rows' ci_due passes", fmt.Sprintf("ALTER TABLE events.issue_ci_rows UPDATE ci_due = toDateTime64('%s', 3, 'UTC') "+
			"WHERE issue_key = '%s' AND ci_due IS NOT NULL SETTINGS mutations_sync = 2", at, issue))
	}
}

// computeParts runs the parts refresh once for each of the issue's heads, then checks that its parts
// are ready to publish. In these cases a head weighs 4 to 8 CI rows (its jobs and its run attempt),
// so at the parts refresh's budget of 8 no two heads fit in one part: each head gets a part of its
// own, and the refresh computes one part with CI rows a run.
func (c *ciParts) computeParts(issue string, heads int) {
	c.t.Helper()
	for range heads {
		c.refreshParts()
	}
	if got := c.state(issue); !strings.HasPrefix(got, "ready to publish") {
		c.t.Fatalf("after %d parts runs, one for each of its heads, %s's parts state is %q, want ready to publish", heads, issue, got)
	}
}

// storedIsOneRead checks that the stored CI rows of issues equal those one read of them computes with
// the CI refresh's own SELECT.
func (c *ciParts) storedIsOneRead(issues ...string) {
	c.t.Helper()
	if got, want := c.query(storedCIRows(issues)), c.query(ciRowsOneRead(c.t, c.main, issues)); got != want {
		c.t.Errorf("the runs stored\n%s\nwant one read's rows\n%s", got, want)
	}
}

// changes counts the issue's rows of events.timeline_changes.
func (c *ciParts) changes(issue string) int {
	c.t.Helper()
	return count(c.t, c.store, "SELECT count() FROM events.timeline_changes WHERE issue_key = '"+issue+"'")
}

// mark marks the issues changed in their order, a millisecond apart, from 10 seconds before now: at or
// after the mark a CI refresh leaves once its queue is empty (10 seconds before its run), and at
// least 10 seconds before the next run's computed_at, so that run's row reads as covered.
func (c *ciParts) mark(issues ...string) {
	c.t.Helper()
	for i, issue := range issues {
		project, _, _ := strings.Cut(issue, "-")
		c.exec("mark "+issue+" changed", fmt.Sprintf("INSERT INTO events.timeline_changes (changed_at, project, issue_key) "+
			"VALUES (now64(3, 'UTC') - INTERVAL 10 SECOND + toIntervalMillisecond(%d), '%s', '%s')", i, project, issue))
	}
}

// lastRun is the issues of the newest CI rows of project, by key.
func (c *ciParts) lastRun(project string) string {
	c.t.Helper()
	return c.query("SELECT arrayStringConcat(groupArray(issue_key), ',') FROM (SELECT issue_key FROM events.issue_ci_rows WHERE project = '" + project +
		"' AND computed_at = (SELECT max(computed_at) FROM events.issue_ci_rows WHERE project = '" + project + "') ORDER BY issue_key)")
}

func (c *ciParts) rows(issue string) int {
	c.t.Helper()
	return count(c.t, c.store, "SELECT count() FROM events.issue_ci_rows WHERE issue_key = '"+issue+"'")
}

// state is the issue's row of events.issue_ci_parts_state: its state, its parts done of its part
// count and its weight; empty where the view names no parts of it.
func (c *ciParts) state(issue string) string {
	c.t.Helper()
	return c.query("SELECT concat(state, ' ', toString(parts_done), '/', toString(part_count), ' weight ', toString(weight)) " +
		"FROM events.issue_ci_parts_state WHERE issue_key = '" + issue + "'")
}

// covered counts the issues of project whose newest CI row was computed more than 10 seconds after
// their newest change, as Activity's per-copy counts read a covered issue.
func (c *ciParts) covered(project string) int {
	c.t.Helper()
	return count(c.t, c.store, "SELECT count() FROM (SELECT project, issue_key, max(changed_at) AS newest FROM events.timeline_changes "+
		"WHERE project = '"+project+"' GROUP BY project, issue_key) AS ch INNER JOIN (SELECT project, issue_key, max(computed_at) AS computed "+
		"FROM events.issue_ci_rows GROUP BY project, issue_key) AS s ON s.project = ch.project AND s.issue_key = ch.issue_key "+
		"WHERE ch.newest <= s.computed - INTERVAL 10 SECOND")
}

// computations lists, per part of the issue with CI rows (weight above 0: a part with none is one row
// of no group, groups 1), how many times the parts refresh computed it.
func (c *ciParts) computations(issue string) string {
	c.t.Helper()
	return c.query("SELECT toString(groupArray(n)) FROM (SELECT part, uniqExact(computed_at) AS n FROM events.issue_ci_parts " +
		"WHERE issue_key = '" + issue + "' AND weight > 0 GROUP BY part ORDER BY part)")
}

// ciRowsOneRead is the CI refresh's own SELECT over issues at once, with no batch and nothing to
// publish, each row as stored reads it (storedCIRows): the refresh reads its rows from
// events.issue_ci_rows_of with its plan, and this reads that view with a plan of issues alone.
func ciRowsOneRead(t *testing.T, query string, issues []string) string {
	t.Helper()
	if !strings.Contains(query, "\nSELECT * FROM events.issue_ci_rows_of(plan = assumeNotNull(plan))\n") {
		t.Fatalf("control: the CI refresh's query does not read its rows from events.issue_ci_rows_of:\n%s", query)
	}
	var list []string
	for _, issue := range issues {
		project, _, _ := strings.Cut(issue, "-")
		list = append(list, fmt.Sprintf("('%s', '%s')", project, issue))
	}
	plan := "([], [" + strings.Join(list, ", ") + "], [], ('2026-01-01 00:00:00', '', ''))"
	return "SELECT issue_key, toString((arraySort(ci_waits), ci_total, ci_due, arraySort(ci_claims))) FROM events.issue_ci_rows_of(plan = " + plan +
		") ORDER BY issue_key SETTINGS join_use_nulls = 0, max_threads = 2, query_plan_join_swap_table = 0"
}

func storedCIRows(issues []string) string {
	return "SELECT issue_key, toString((arraySort(ci_waits), ci_total, ci_due, arraySort(ci_claims))) FROM events.issue_ci_rows FINAL " +
		"WHERE issue_key IN ('" + strings.Join(issues, "', '") + "') ORDER BY issue_key"
}

// The CI refresh stops a run where the CI rows of its issues would pass its budget, and an issue
// heavier than the budget goes to the parts refresh (ciPartsMigration). An issue's weight is the rows
// of events.ci_jobs_by_head and events.ci_runs_by_head on the heads of its credited pull requests.
// Five issues of 4, 4, 6, 2 and 3 rows and a sixth of two heads of 7 rows, with the CI refresh's
// budget cut to 8: the runs take the first two, the next two and the fifth, each from the mark the
// run before it left, and never the sixth; the five's rows equal those one read of them computes
// with the refresh's own SELECT. Controls: the comparison of rows finds an issue left out; and at the
// migration's budget one run stores all six, the sixth too, and the same rows of the five again.
func TestTheCIRefreshStopsARunAtItsBudgetOfCIRows(t *testing.T) {
	c := newCIParts(t, ciRefresh)
	for n, jobs := range []int{3, 3, 5, 1, 2} {
		c.issue("CIW", n+1, ciHead{jobs: jobs})
	}
	c.issue("CIW", 6, ciHead{jobs: 6, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.mark(c.issues...)
	c.budget(8, ciRefresh)
	for run, want := range []string{"CIW-1,CIW-2", "CIW-3,CIW-4", "CIW-5"} {
		c.refreshCI()
		if got := c.lastRun("CIW"); got != want {
			t.Fatalf("run %d stored %q, want %q", run+1, got, want)
		}
		if run < 2 {
			next := fmt.Sprintf("CIW-%d", 3+2*run)
			mark := c.query("SELECT toString((SELECT max(through) FROM events.issue_ci_rows)), toString((SELECT " +
				"min((changed_at, toString(project), issue_key)) FROM events.timeline_changes WHERE issue_key = '" + next + "'))")
			if through, first, _ := strings.Cut(mark, "\t"); through != first {
				t.Errorf("after run %d the mark is %s, want %s's first change %s", run+1, through, next, first)
			}
		}
	}
	if n := c.rows("CIW-6"); n != 0 {
		t.Fatalf("the CI refresh stored %d rows of CIW-6, heavier than its budget, want none", n)
	}
	five := c.issues[:5]
	stored := storedCIRows(five)
	want := c.query(ciRowsOneRead(t, c.main, five))
	if got := c.query(stored); got != want {
		t.Errorf("the runs stored\n%s\nwant one read's rows\n%s", got, want)
	}
	if strings.Count(want, "\n") != len(five)-1 {
		t.Fatalf("control: one read of the five issues gives no row of each:\n%s", want)
	}
	if dropped := c.query(stored + " LIMIT 4"); dropped == want {
		t.Fatalf("control: the comparison of rows finds no issue left out")
	}
	c.restore(c.main)
	c.mark(c.issues...)
	c.refreshCI()
	if got := c.lastRun("CIW"); got != strings.Join(c.issues, ",") {
		t.Fatalf("control: at the migration's budget one run stored %q, want all six", got)
	}
	if got := c.query(stored); got != want {
		t.Errorf("at the migration's budget the run stored the five's rows as\n%s\nwant\n%s", got, want)
	}
}

// The parts refresh computes an issue heavier than its budget in parts of at most the budget, a head
// never split, one part with CI rows a run, and the CI refresh publishes the issue once every part is
// done for its inputs now. An issue of two heads of 7 rows, with both budgets cut to 8: the first parts
// run computes one part. A late job on that part's head, received now, makes that part stale: the next
// run computes the other part, not computed yet, first, and the issue's parts read 'parts stale'. The
// CI due refresh marks it changed, and the run after computes the late job's part again. Then the CI
// refresh publishes the issue with the late job: 13 jobs, and ci_claims the union of its claims, one
// interval for each head's hour and one for the late job. Control: after the first run a part is missing.
func TestThePartsRefreshComputesOnePartOfAnIssueARun(t *testing.T) {
	c := newCIParts(t, ciRefresh, ciPartsRefresh, ciDue)
	c.issue("CIP", 1, ciHead{jobs: 6, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.mark("CIP-1")
	c.budget(8, ciRefresh, ciPartsRefresh)
	c.refreshParts()
	if got := c.state("CIP-1"); !strings.HasPrefix(got, "parts missing") {
		t.Fatalf("control: after one parts run CIP-1's parts state is %q, want parts missing", got)
	}
	c.lateJob("CIP", 1, c.headInDonePart("CIP", 1, 2), 77)
	c.refreshParts()
	if got := c.computations("CIP-1"); got != "[1,1]" {
		t.Fatalf("after the late job the parts refresh computed CIP-1's parts %s times, want each once, the part not computed yet second", got)
	}
	if got := c.state("CIP-1"); !strings.HasPrefix(got, "parts stale") {
		t.Fatalf("after two parts runs and the late job CIP-1's parts state is %q, want parts stale", got)
	}
	c.refresh(ciDue)
	c.refreshParts()
	if got := c.state("CIP-1"); !strings.HasPrefix(got, "ready to publish") {
		t.Fatalf("after three parts runs CIP-1's parts state is %q, want ready to publish", got)
	}
	if got := c.computations("CIP-1"); strings.Count(got, "2") != 1 || strings.Count(got, "1") != 1 {
		t.Errorf("the parts refresh computed CIP-1's two parts %s times, want the late job's part twice and the other once", got)
	}
	if got := count(t, c.store, "SELECT max(weight) FROM events.issue_ci_parts WHERE issue_key = 'CIP-1'"); got > 8 {
		t.Errorf("a part of CIP-1 weighs %d rows, more than the budget of 8", got)
	}
	c.refreshCI()
	if got := c.lastRun("CIP"); got != "CIP-1" {
		t.Fatalf("the CI refresh after CIP-1's parts stored %q, want CIP-1", got)
	}
	if got := c.jobs("CIP-1"); got != "13" {
		t.Errorf("CIP-1 is published with %s jobs, want 13, its late job among them", got)
	}
	if got := c.claims("CIP-1"); got != ciClaimsWithLateJob {
		t.Errorf("CIP-1's ci_claims is %s, want the union of its claims %s", got, ciClaimsWithLateJob)
	}
}

// The CI refresh publishes an issue in parts only from parts computed for its inputs now. An issue of
// two heads of 7 rows, with both budgets cut to 8: after two parts runs every part is done, and then a
// late job on one head changes that part's inputs. events.issue_ci_parts_state reads the issue 'parts
// stale', and the CI refresh, which publishes only an issue ready to publish, stores no row of it.
// Control: before the late job the issue reads ready to publish.
func TestTheCIRefreshPublishesNoIssueFromAStalePart(t *testing.T) {
	c := newCIParts(t, ciRefresh, ciPartsRefresh)
	c.issue("CIS", 1, ciHead{jobs: 6, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.mark("CIS-1")
	c.budget(8, ciRefresh, ciPartsRefresh)
	c.refreshParts()
	c.refreshParts()
	if got := c.state("CIS-1"); !strings.HasPrefix(got, "ready to publish") {
		t.Fatalf("control: after two parts runs CIS-1's parts state is %q, want ready to publish", got)
	}
	c.lateJob("CIS", 1, 0, 77)
	if got := c.state("CIS-1"); !strings.HasPrefix(got, "parts stale") {
		t.Fatalf("after a late job CIS-1's parts state is %q, want parts stale", got)
	}
	c.refreshCI()
	if n := c.rows("CIS-1"); n != 0 {
		t.Errorf("the CI refresh stored %d rows of CIS-1 from a part computed before its late job, want none", n)
	}
}

// A publish whose issue lost a part after the plan read it stores no row of that issue: a part's TTL
// can remove it between the CI refresh's plan, which read the issue ready to publish, and the read
// that builds its row. Issue CIG-1 of two heads of 7 rows, with the parts budget cut to 8, its parts
// ready. With one part's rows deleted, as its TTL deletes them, events.issue_ci_published_of gives no
// row of it at its part count, and events.issue_ci_rows_of, read with the plan of that publish, gives
// none either: neither the other part's CI alone nor an empty row. Controls: before the deletion the
// two views give the issue's rows, its 12 jobs in the row of the publish; and after it the state view
// reads the issue 'parts missing', so no later plan publishes it.
func TestAPublishOfAnIssueThatLostAPartStoresNoRowOfIt(t *testing.T) {
	c := newCIParts(t, ciPartsRefresh)
	c.issue("CIG", 1, ciHead{jobs: 6, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.mark("CIG-1")
	c.budget(8, ciPartsRefresh)
	c.computeParts("CIG-1", 2)
	ready := strings.Split(c.query("SELECT part_count, toString(parts_at) FROM events.issue_ci_parts_state WHERE issue_key = 'CIG-1'"), "\t")
	if len(ready) != 2 {
		t.Fatalf("control: events.issue_ci_parts_state gives CIG-1 as %q, want its part count and parts_at", ready)
	}
	published := "SELECT count() FROM events.issue_ci_published_of(stored = [('CIG', 'CIG-1', " + ready[0] + ")])"
	rows := "SELECT count(), toString(groupArray(tupleElement(ci_total[1], 1))) FROM events.issue_ci_rows_of(plan = ([('CIG', 'CIG-1', " + ready[0] +
		", '" + ready[1] + "')], [], [], ('2026-01-01 00:00:00', '', ''))) SETTINGS join_use_nulls = 0, max_threads = 2, query_plan_join_swap_table = 0"
	if got := count(t, c.store, published); got == 0 {
		t.Fatalf("control: events.issue_ci_published_of gives no row of CIG-1 with every part there")
	}
	if got := c.query(rows); got != "1\t[12]" {
		t.Fatalf("control: the row of CIG-1's publish with every part there is %q, want one row of 12 jobs", got)
	}
	gone := c.query("SELECT min(part) FROM events.issue_ci_parts WHERE issue_key = 'CIG-1' AND weight > 0")
	c.exec("part "+gone+"'s TTL", "ALTER TABLE events.issue_ci_parts DELETE WHERE issue_key = 'CIG-1' AND part = "+gone+" SETTINGS mutations_sync = 2")
	if got := c.state("CIG-1"); !strings.HasPrefix(got, "parts missing") {
		t.Fatalf("control: with one part gone CIG-1's parts state is %q, want parts missing", got)
	}
	if got := count(t, c.store, published); got != 0 {
		t.Errorf("with one of its %s parts gone events.issue_ci_published_of gives %d rows of CIG-1, want none", ready[0], got)
	}
	if got := c.query(rows); got != "0\t[]" {
		t.Errorf("with one of its %s parts gone the row of CIG-1's publish is %q, want no row", ready[0], got)
	}
}

// The CI refresh stores an issue in parts once every part is done for its inputs now, in one run, and
// the count of covered issues waits for it. Issue A of 2 rows, and issue B of two heads of 8 rows that
// share one job, with both budgets cut to 8. After the first parts run the CI refresh stores A alone,
// and 1 issue is covered; after the second parts run it publishes B alone, and 2 are. The rows equal
// those one read of the two computes with the refresh's own SELECT: the shared job counts once in B's
// row, since each part stores its distinct counts as states, which the publish merges, and B's
// ci_claims is the union of its claims, one interval for each head's hour. Controls: B's heads are in
// two parts; the parts' own job counts add the shared job twice; B's raw claims are many more than
// their union; the comparison of rows finds an issue left out; and B marked changed again reads as
// not covered.
func TestTheCIRefreshPublishesAnIssueInPartsInOneRun(t *testing.T) {
	c := newCIParts(t, ciRefresh, ciPartsRefresh)
	const shared = 424242
	c.issue("CIX", 1, ciHead{jobs: 1})
	c.issue("CIX", 2, ciHead{jobs: 6, hour: 1, shared: shared}, ciHead{jobs: 6, hour: 2, shared: shared})
	c.mark("CIX-1", "CIX-2")
	c.budget(8, ciRefresh, ciPartsRefresh)
	c.refreshParts()
	c.refreshCI()
	if got := c.lastRun("CIX"); got != "CIX-1" {
		t.Fatalf("while CIX-2's parts were computed the CI refresh stored %q, want CIX-1", got)
	}
	if n, covered := c.rows("CIX-2"), c.covered("CIX"); n != 0 || covered != 1 {
		t.Fatalf("after the first parts run CIX-2 has %d CI rows and %d issues are covered, want none and 1", n, covered)
	}
	c.refreshParts()
	if got := c.state("CIX-2"); !strings.HasPrefix(got, "ready to publish") {
		t.Fatalf("after two parts runs CIX-2's parts state is %q, want ready to publish", got)
	}
	if got := count(t, c.store, "SELECT uniqExact(part) FROM events.issue_ci_parts WHERE issue_key = 'CIX-2' AND weight > 0"); got != 2 {
		t.Fatalf("control: the parts refresh computed CIX-2's two heads in %d parts, want 2", got)
	}
	c.refreshCI()
	if got := c.lastRun("CIX"); got != "CIX-2" {
		t.Fatalf("the CI refresh after CIX-2's parts stored %q, want CIX-2 alone", got)
	}
	if got := c.state("CIX-2"); !strings.HasPrefix(got, "published") {
		t.Errorf("CIX-2's parts state is %q, want published", got)
	}
	if got := c.covered("CIX"); got != 2 {
		t.Errorf("after CIX-2 is published %d issues are covered, want 2", got)
	}
	if stale := staleCIIssues(t, c.store); stale != 0 {
		t.Errorf("after the runs %d issues are stale, want none", stale)
	}
	stored := storedCIRows(c.issues)
	want := c.query(ciRowsOneRead(t, c.main, c.issues))
	if got := c.query(stored); got != want {
		t.Errorf("the runs stored\n%s\nwant one read's rows\n%s", got, want)
	}
	if got := c.jobs("CIX-2"); got != "13" {
		t.Errorf("CIX-2's stored job count is %s, want 13: 12 jobs of its own and the shared job once", got)
	}
	if added := c.query("SELECT sum(finalizeAggregation(job_count)) FROM events.issue_ci_parts WHERE issue_key = 'CIX-2' AND repo = '' AND groups > 0"); added != "14" {
		t.Errorf("control: the parts' own job counts add to %s, want 14, the shared job twice", added)
	}
	// The store's TabSeparated answers escape each quote (\').
	claims := c.claims("CIX-2")
	if wantClaims := `[(\'2026-12-10 10:01:00.000\',\'2026-12-10 10:05:00.000\'),(\'2026-12-10 11:01:00.000\',\'2026-12-10 11:05:00.000\')]`; claims != wantClaims {
		t.Errorf("CIX-2's ci_claims is %s, want the union of its claims %s", claims, wantClaims)
	}
	if raw := count(t, c.store, "SELECT 2 * count() FROM events.ci_jobs_by_head WHERE repository = 'acme/cix' AND head_sha IN ('"+
		headSHA("CIX", 2, 0)+"', '"+headSHA("CIX", 2, 1)+"')"); raw != 28 {
		t.Errorf("control: CIX-2 has %d raw claims (a queue and a run of each job), want 28, many more than its union", raw)
	}
	if strings.Count(want, "\n") != len(c.issues)-1 || !strings.Contains(want, `(\'acme/cix\',702,13,`) {
		t.Fatalf("control: one read of the issues gives no row of each, or not CIX-2's 13 jobs:\n%s", want)
	}
	if dropped := c.query(stored + " LIMIT 1"); dropped == want {
		t.Fatalf("control: the comparison of rows finds no issue left out")
	}
	c.mark("CIX-2")
	if got := c.covered("CIX"); got != 1 {
		t.Fatalf("control: CIX-2 marked changed again leaves %d issues covered, want 1", got)
	}
}

// A change of a published issue outside its CI (a comment, a stage; here a mark alone) leaves its
// parts' inputs as they were, so the CI refresh stores its row again, the same CI computed now, with
// no part computed again, and the issue reads as covered again. An issue of two heads of 7 rows, with
// both budgets cut to 8, published after two parts runs. Control: the issue marked changed reads as
// not covered until that run. TestALateJobKeepsAPublishedIssuesRowFromBeingStoredAgain runs the same
// with a part's inputs changed.
func TestAChangeOutsideAPublishedIssuesCIStoresItsRowAgain(t *testing.T) {
	c := newCIParts(t, ciRefresh, ciPartsRefresh)
	c.issue("CIO", 1, ciHead{jobs: 6, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.mark("CIO-1")
	c.budget(8, ciRefresh, ciPartsRefresh)
	c.refreshParts()
	c.refreshParts()
	c.refreshCI()
	if got, covered := c.state("CIO-1"), c.covered("CIO"); !strings.HasPrefix(got, "published") || covered != 1 {
		t.Fatalf("after two parts runs and a CI refresh CIO-1's parts state is %q and %d issues are covered, want published and 1", got, covered)
	}
	before, computed, at := c.query(storedCIRows(c.issues)), c.computations("CIO-1"), c.computedAt("CIO-1")
	c.mark("CIO-1")
	if got := c.covered("CIO"); got != 0 {
		t.Fatalf("control: CIO-1 marked changed again leaves %d issues covered, want none", got)
	}
	c.refreshCI()
	if got := c.computedAt("CIO-1"); got == at {
		t.Fatalf("after a change outside its CI the CI refresh left CIO-1's row as the publish stored it at %s, want it stored again", at)
	}
	if got := c.covered("CIO"); got != 1 {
		t.Errorf("after CIO-1 changed outside its CI and a CI refresh, %d issues are covered, want 1", got)
	}
	if got := c.query(storedCIRows(c.issues)); got != before {
		t.Errorf("CIO-1's row stored again is\n%s\nwant the row it had\n%s", got, before)
	}
	if got := c.computations("CIO-1"); got != computed {
		t.Errorf("the parts refresh computed CIO-1's parts %s times, want %s as before", got, computed)
	}
}

// A late job on a published issue's head changes that part's inputs. Its delivery marks the issue
// changed, but the CI refresh does not store the issue's row again from the parts computed before it:
// the row stays as the publish stored it until the parts refresh computes that part again. An issue of
// two heads of 7 rows, with both budgets cut to 8, published after two parts runs, then a late job on
// its first head. Controls: the issue is stale by the CI refresh's rule, so the run read it;
// events.issue_ci_parts_state still reads it published; and with the parts' inputs unchanged the same
// run stores the row again (TestAChangeOutsideAPublishedIssuesCIStoresItsRowAgain).
func TestALateJobKeepsAPublishedIssuesRowFromBeingStoredAgain(t *testing.T) {
	c := newCIParts(t, ciRefresh, ciPartsRefresh)
	c.issue("CIL", 1, ciHead{jobs: 6, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.mark("CIL-1")
	c.budget(8, ciRefresh, ciPartsRefresh)
	c.refreshParts()
	c.refreshParts()
	c.refreshCI()
	if got := c.state("CIL-1"); !strings.HasPrefix(got, "published") {
		t.Fatalf("after two parts runs and a CI refresh CIL-1's parts state is %q, want published", got)
	}
	before, at := c.query(storedCIRows(c.issues)), c.computedAt("CIL-1")
	c.lateJob("CIL", 1, 0, 77)
	c.refreshCI()
	if got := c.computedAt("CIL-1"); got != at {
		t.Errorf("the CI refresh stored CIL-1's row again at %s from parts computed before its late job, want the row the publish stored at %s", got, at)
	}
	if got := c.query(storedCIRows(c.issues)); got != before {
		t.Errorf("CIL-1's row is\n%s\nwant the row the publish stored\n%s", got, before)
	}
	if stale := staleCIIssues(t, c.store); stale != 1 {
		t.Errorf("control: after the late job %d issues are stale by the CI refresh's rule, want CIL-1", stale)
	}
	if got := c.state("CIL-1"); !strings.HasPrefix(got, "published") {
		t.Errorf("control: after the late job CIL-1's parts state is %q, want published", got)
	}
}

// A published issue whose part's inputs change is published again, with the change, once the parts
// refresh has computed that part again. An issue of two heads of 7 rows, with both budgets cut to 8,
// published after two parts runs; then a late job on its first head. The next parts run computes the
// late job's part alone, and the CI refresh publishes the issue again with 13 jobs and the late job's
// claim in its ci_claims. Control: the issue was published with 12 jobs before the late job.
func TestAPublishedIssueIsPublishedAgainWithItsLateJob(t *testing.T) {
	c := newCIParts(t, ciRefresh, ciPartsRefresh)
	c.issue("CIR", 1, ciHead{jobs: 6, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.mark("CIR-1")
	c.budget(8, ciRefresh, ciPartsRefresh)
	c.refreshParts()
	c.refreshParts()
	c.refreshCI()
	if got, jobs := c.state("CIR-1"), c.jobs("CIR-1"); !strings.HasPrefix(got, "published") || jobs != "12" {
		t.Fatalf("control: after two parts runs and a CI refresh CIR-1's parts state is %q with %s jobs, want published with 12", got, jobs)
	}
	c.lateJob("CIR", 1, 0, 77)
	c.refreshParts()
	if got := c.state("CIR-1"); !strings.HasPrefix(got, "ready to publish") {
		t.Fatalf("after the late job and a parts run CIR-1's parts state is %q, want ready to publish", got)
	}
	if got := c.computations("CIR-1"); strings.Count(got, "2") != 1 || strings.Count(got, "1") != 1 {
		t.Errorf("the parts refresh computed CIR-1's two parts %s times, want the late job's part twice and the other once", got)
	}
	c.refreshCI()
	if got := c.lastRun("CIR"); got != "CIR-1" {
		t.Fatalf("the CI refresh after the late job's part stored %q, want CIR-1", got)
	}
	if got, jobs := c.state("CIR-1"), c.jobs("CIR-1"); !strings.HasPrefix(got, "published") || jobs != "13" {
		t.Errorf("CIR-1's parts state is %q with %s jobs, want published with 13, its late job among them", got, jobs)
	}
	if got := c.claims("CIR-1"); got != ciClaimsWithLateJob {
		t.Errorf("CIR-1's ci_claims is %s, want the union of its claims %s", got, ciClaimsWithLateJob)
	}
}

// An issue whose parts are all done but whose weight is above the publish ceiling is never stored:
// events.issue_ci_parts_state names it 'above publish ceiling', it has no CI row, and it does not
// count as covered. An issue of two heads of 7 rows, with both budgets cut to 8 and the ceiling to
// 13. Controls: at the migration's ceiling the CI refresh publishes it and it counts as covered; and
// with its parts deleted the state view no longer names it, so the check that it names the issue can
// fail.
func TestAnIssueAboveThePublishCeilingIsNeverCounted(t *testing.T) {
	c := newCIParts(t, ciRefresh, ciPartsRefresh)
	c.issue("CIC", 1, ciHead{jobs: 6, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.mark("CIC-1")
	c.budget(8, ciRefresh, ciPartsRefresh)
	c.ceiling(13)
	c.refreshParts()
	c.refreshParts()
	if got := c.state("CIC-1"); !strings.HasPrefix(got, "above publish ceiling") || !strings.HasSuffix(got, "weight 14") {
		t.Fatalf("CIC-1's parts state is %q, want above publish ceiling with weight 14", got)
	}
	c.refreshCI()
	if n, covered := c.rows("CIC-1"), c.covered("CIC"); n != 0 || covered != 0 {
		t.Fatalf("above the ceiling CIC-1 has %d CI rows and %d issues are covered, want none", n, covered)
	}
	c.restore(c.stateView)
	c.refreshCI()
	if n, covered := c.rows("CIC-1"), c.covered("CIC"); n != 1 || covered != 1 {
		t.Fatalf("control: at the migration's ceiling CIC-1 has %d CI rows and %d issues are covered, want 1 and 1", n, covered)
	}
	c.exec("delete CIC-1's parts", "ALTER TABLE events.issue_ci_parts DELETE WHERE issue_key = 'CIC-1' SETTINGS mutations_sync = 2")
	if got := c.state("CIC-1"); got != "" {
		t.Fatalf("control: with its parts deleted the state view still names CIC-1: %q", got)
	}
}

// A CI row stored before ciPartsMigration holds the raw claims of its issue: the queue and the
// execution of each closed job, apart and in no order. REFERENCE.md's one-time rewrite stores the
// union of a row's claims in their place and keeps every other column, computed_at and parts_at
// too, so the row is as old as before and names the same parts. After it, REFERENCE.md's completion
// read reads 0, and a row that held its union already is as it was. Controls: the raw row has more
// claims than their union, and before the rewrite the completion read counts that row and only that row.
func TestARowStoredBeforeTheUnionGetsTheUnionOfItsClaims(t *testing.T) {
	c := newCIParts(t, ciRefresh)
	c.issue("CIU", 1, ciHead{jobs: 3}, ciHead{jobs: 2, hour: 2})
	c.issue("CIU", 2, ciHead{jobs: 1})
	c.mark("CIU-1", "CIU-2")
	c.refreshCI()
	// The store's TabSeparated answers escape each quote (\').
	const union = `[(\'2026-12-10 09:01:00.000\',\'2026-12-10 09:05:00.000\'),(\'2026-12-10 11:01:00.000\',\'2026-12-10 11:05:00.000\')]`
	claims := func(issue string) string {
		t.Helper()
		return c.query("SELECT toString(ci_claims) FROM events.issue_ci_rows FINAL WHERE issue_key = '" + issue + "'")
	}
	others := func(issue string) string {
		t.Helper()
		return c.query("SELECT toString((ci_waits, ci_total, ci_due, through, computed_at, parts_at)) FROM events.issue_ci_rows FINAL WHERE issue_key = '" + issue + "'")
	}
	if got := claims("CIU-1"); got != union {
		t.Fatalf("the CI refresh stored CIU-1's claims as %s, want their union %s", got, union)
	}
	var raw []string
	for _, hour := range []string{"11", "09", "11", "09", "09"} {
		at := "2026-12-10 " + hour + ":0"
		raw = append(raw, fmt.Sprintf("('%[1]s2:00', '%[1]s5:00')", at), fmt.Sprintf("('%[1]s1:00', '%[1]s2:00')", at))
	}
	c.exec("store CIU-1's row with its raw claims, as the CI refresh stored it before the migration, with a parts_at",
		"INSERT INTO events.issue_ci_rows (project, issue_key, ci_waits, ci_total, ci_due, ci_claims, through, computed_at, parts_at) "+
			"SELECT project, issue_key, ci_waits, ci_total, ci_due, CAST(["+strings.Join(raw, ", ")+"], "+
			"'Array(Tuple(DateTime64(3, \\'UTC\\'), DateTime64(3, \\'UTC\\')))'), through, computed_at + INTERVAL 1 MILLISECOND, "+
			"toNullable(computed_at) FROM events.issue_ci_rows FINAL WHERE issue_key = 'CIU-1'")
	if got := count(t, c.store, "SELECT length(ci_claims) FROM events.issue_ci_rows FINAL WHERE issue_key = 'CIU-1'"); got != 10 {
		t.Fatalf("control: CIU-1's raw row holds %d claims, want 10, more than the 2 of their union", got)
	}
	rawRow, unionRow, unionClaims := others("CIU-1"), others("CIU-2"), claims("CIU-2")
	rewrite := referenceSQL(t, "INSERT INTO events.issue_ci_rows (project, issue_key, ci_waits, ci_total, ci_due, ci_claims, through, computed_at, parts_at)")
	check := referenceSQL(t, "SELECT count() AS raw_rows FROM events.issue_ci_rows FINAL")
	if len(rewrite) != 1 || len(check) != 1 {
		t.Fatalf("REFERENCE.md's rewrite is %d statements and its completion read %d, want 1 and 1", len(rewrite), len(check))
	}
	if got := count(t, c.store, check[0]+" AND project = 'CIU'"); got != 1 {
		t.Fatalf("control: before the rewrite the completion read counts %d rows of CIU, want 1, CIU-1's raw row", got)
	}
	c.exec("REFERENCE.md's rewrite", rewrite[0])
	if got := claims("CIU-1"); got != union {
		t.Errorf("after the rewrite CIU-1's claims are %s, want their union %s", got, union)
	}
	if got := others("CIU-1"); got != rawRow {
		t.Errorf("the rewrite changed CIU-1's other columns to %s, want them as they were, %s", got, rawRow)
	}
	if got, gotClaims := others("CIU-2"), claims("CIU-2"); got != unionRow || gotClaims != unionClaims {
		t.Errorf("the rewrite changed CIU-2, which held its union, to %s %s, want %s %s", got, gotClaims, unionRow, unionClaims)
	}
	if got := count(t, c.store, check[0]+" AND project = 'CIU'"); got != 0 {
		t.Errorf("after the rewrite the completion read counts %d rows of CIU, want 0", got)
	}
}

// staleCIIssues counts the issues the CI refresh's rule reads as stale from its mark on.
func staleCIIssues(t *testing.T, store *telemetrytest.Store) int {
	t.Helper()
	return count(t, store, "SELECT uniqExact(c.project, c.issue_key) FROM events.timeline_changes AS c LEFT JOIN (SELECT project, issue_key, max(computed_at) AS computed_at "+
		"FROM events.issue_ci_rows GROUP BY project, issue_key) AS s ON s.project = c.project AND s.issue_key = c.issue_key "+
		"WHERE (c.changed_at, toString(c.project), c.issue_key) >= (SELECT max(through) FROM events.issue_ci_rows) "+
		"AND c.changed_at > s.computed_at - INTERVAL 10 SECOND SETTINGS join_use_nulls = 0")
}

// A background merge of a delivery table changes no part's fingerprint, so it leaves an issue in parts
// ready to publish, and an issue whose parts are stale takes no place of one that is ready. Issue CIM-1
// of two heads of 6 and 7 rows, one job of its first head delivered queued and then completed in two
// inserts, as GitHub delivers a job, while the merges of events.ci_jobs_by_head are stopped; and four
// issues whose parts were computed an hour ago from inputs that no head gives now. With both budgets
// cut to 8, CIM-1 is ready to publish after its parts runs, and still after OPTIMIZE ... FINAL of the
// three delivery tables; one CI run then publishes it, equal to one read of it. The four read 'parts
// stale' and store no row. Control: the job had two rows before the merge and one after it.
func TestABackgroundMergeLeavesAnIssueInPartsReadyToPublish(t *testing.T) {
	c := newCIParts(t, ciRefresh, ciPartsRefresh)
	for n := 1; n <= 4; n++ {
		for part := range 2 {
			c.exec("parts computed from inputs no head gives now", fmt.Sprintf("INSERT INTO events.issue_ci_parts (project, issue_key, part_count, part, "+
				"computed_at, through, fingerprint, groups, weight, due, repo, number) VALUES ('CIQ', 'CIQ-%d', 2, %d, now64(3) - INTERVAL 1 HOUR + "+
				"toIntervalMillisecond(%d), ('2026-01-01 00:00:00', '', ''), (1, 1, 1, 1, 1, 1, 1, 1), 1, 5, NULL, '', 0)", n, part, n))
		}
	}
	c.exec("stop the merges of the job deliveries", "SYSTEM STOP MERGES events.ci_jobs_by_head")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := c.store.Client(telemetrytest.Admin).Exec(ctx, "SYSTEM START MERGES events.ci_jobs_by_head"); err != nil {
			t.Errorf("start the merges of the job deliveries again: %v", err)
		}
	})
	c.pullRequest("CIM", 1, ciHead{jobs: 5, hour: 1}, ciHead{jobs: 6, hour: 2})
	sha := headSHA("CIM", 1, 0)
	for _, delivery := range []string{
		"1, 'queued', '', 'build', '2026-12-10 10:01:00', NULL, NULL, '2026-12-10 10:01:30'",
		"4, 'completed', 'success', 'build', '2026-12-10 10:01:00', '2026-12-10 10:02:00', '2026-12-10 10:05:00', '2026-12-10 10:05:30'",
	} {
		c.exec("a delivery of job 55", fmt.Sprintf("INSERT INTO events.ci_jobs_by_head (repository, head_sha, job_id, run_id, run_attempt, action_rank, "+
			"status, conclusion, name, created_at, started_at, completed_at, received_at) VALUES ('acme/cim', '%s', 55, "+
			"cityHash64('CIM', 1, 0) %% 1000000000, 1, %s)", sha, delivery))
	}
	c.credit("CIM", 701, "CIM-1", 9101)
	c.mark("CIM-1")
	c.budget(8, ciRefresh, ciPartsRefresh)
	c.computeParts("CIM-1", 2)
	job55 := "SELECT count() FROM events.ci_jobs_by_head WHERE job_id = 55 AND head_sha = '" + sha + "'"
	before := count(t, c.store, job55)
	c.exec("start the merges of the job deliveries", "SYSTEM START MERGES events.ci_jobs_by_head")
	for _, table := range []string{"ci_jobs_by_head", "ci_runs_by_head", "ci_markers"} {
		c.exec("merge "+table, "OPTIMIZE TABLE events."+table+" FINAL")
	}
	if after := count(t, c.store, job55); before != 2 || after != 1 {
		t.Fatalf("control: job 55 had %d rows before the merge and %d after, want 2 and 1", before, after)
	}
	if got := c.state("CIM-1"); !strings.HasPrefix(got, "ready to publish") {
		t.Fatalf("after the merge CIM-1's parts state is %q, want ready to publish", got)
	}
	c.refreshCI()
	if n := c.rows("CIM-1"); n != 1 {
		t.Fatalf("one CI run after the merge stored %d rows of CIM-1, want 1 (parts state %q)", n, c.state("CIM-1"))
	}
	c.storedIsOneRead("CIM-1")
	for n := 1; n <= 4; n++ {
		issue := fmt.Sprintf("CIQ-%d", n)
		if got := c.state(issue); !strings.HasPrefix(got, "parts stale") {
			t.Errorf("%s's parts state is %q, want parts stale", issue, got)
		}
		if rows := c.rows(issue); rows != 0 {
			t.Errorf("the CI refresh stored %d rows of %s, whose parts are stale, want none", rows, issue)
		}
	}
}

// An issue in parts whose CI keeps changing holds the parts refresh for one computation of each of its
// parts, not for as long as it changes. Issues CIH-1 and CIH-2, each of two heads of 7 rows, marked in
// that order, with the parts refresh's budget cut to 8; after each of four parts runs a late job lands
// on one of CIH-1's heads. The parts refresh computes parts of CIH-2. Control: it computes CIH-1's too.
func TestAnIssueWhoseCIKeepsChangingDoesNotHoldThePartsRefresh(t *testing.T) {
	c := newCIParts(t, ciPartsRefresh)
	c.issue("CIH", 1, ciHead{jobs: 6, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.issue("CIH", 2, ciHead{jobs: 6, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.mark("CIH-1", "CIH-2")
	c.budget(8, ciPartsRefresh)
	for run := range 4 {
		c.refreshParts()
		c.lateJob("CIH", 1, run%2, 900+run)
	}
	if got := c.computations("CIH-1"); got == "[]" {
		t.Fatalf("control: the parts refresh computed no part of CIH-1")
	}
	if got := c.computations("CIH-2"); got == "[]" {
		t.Errorf("in four parts runs while CIH-1's CI kept changing the parts refresh computed no part of CIH-2 (CIH-1's parts %s times)", c.computations("CIH-1"))
	}
}

// A CI row that the CI refresh computed in a batch, while the issue was light, is not the issue's
// publish. Issue CIF-1 of pull request A (3 jobs) and pull request B (two heads of 6 jobs), with both
// budgets cut to 8, is published from its parts with 15 jobs. B's credit is taken back: the CI refresh
// stores A's 3 jobs in a batch. B is credited again: the parts' inputs are those of the publish, and
// the issue reads ready to publish, not published; the next CI run publishes it again with 15 jobs,
// equal to one read of it.
func TestACreditTakenBackAndGivenAgainPublishesTheIssueAgain(t *testing.T) {
	c := newCIParts(t, ciRefresh, ciPartsRefresh)
	c.pullRequest("CIF", 1, ciHead{jobs: 3, hour: 3})
	c.pullRequest("CIF", 2, ciHead{jobs: 6, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.credit("CIF", 701, "CIF-1", 8011)
	c.credit("CIF", 702, "CIF-1", 8021)
	c.mark("CIF-1")
	c.budget(8, ciRefresh, ciPartsRefresh)
	c.computeParts("CIF-1", 3)
	c.refreshCI()
	if got := c.jobs("CIF-1"); got != "15" {
		t.Fatalf("CIF-1 is published with %q jobs, want 15 (parts state %q)", got, c.state("CIF-1"))
	}
	c.credit("CIF", 702, "", 8022)
	c.mark("CIF-1")
	c.refreshCI()
	if got := c.jobs("CIF-1"); got != "3" {
		t.Fatalf("control: with B's credit taken back the CI refresh stored CIF-1 with %q jobs, want A's 3", got)
	}
	c.credit("CIF", 702, "CIF-1", 8023)
	c.mark("CIF-1")
	if got := c.state("CIF-1"); !strings.HasPrefix(got, "ready to publish") {
		t.Fatalf("with B credited again CIF-1's parts state is %q, want ready to publish, since its newest row is the batch's", got)
	}
	c.refreshCI()
	if got := c.jobs("CIF-1"); got != "15" {
		t.Errorf("with B credited again the CI refresh stored CIF-1 with %q jobs, want 15", got)
	}
	c.storedIsOneRead("CIF-1")
}

// A part past its earliest due time is computed again before its issue is published. Issue CID-1 of two
// heads of 6 and 7 rows, one more job of its first head open in a run in progress, so that job's part
// has a due 6 hours after its start, with both budgets cut to 8. Once its parts are ready that due
// passes: the issue reads 'parts stale' and the CI refresh stores no row of it; the CI due refresh marks
// it changed; a parts run computes that part again, and the CI refresh publishes the issue, equal to one
// read of it. Control: one part has a due.
func TestAPartPastItsDueIsComputedAgainBeforeItsIssueIsPublished(t *testing.T) {
	c := newCIParts(t, ciRefresh, ciPartsRefresh, ciDue)
	c.pullRequest("CID", 1, ciHead{jobs: 5, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.openJob("CID", 1, 0, 77, 900000077, true)
	c.credit("CID", 701, "CID-1", 9101)
	c.mark("CID-1")
	c.budget(8, ciRefresh, ciPartsRefresh, ciDue)
	c.computeParts("CID-1", 2)
	if got := count(t, c.store, "SELECT countIf(due IS NOT NULL) FROM events.issue_ci_parts_done WHERE issue_key = 'CID-1'"); got != 1 {
		t.Fatalf("control: %d parts of CID-1 have a due, want 1", got)
	}
	c.passDue("CID-1", true, false)
	if got := c.state("CID-1"); !strings.HasPrefix(got, "parts stale") {
		t.Fatalf("with a part past its due CID-1's parts state is %q, want parts stale", got)
	}
	c.refreshCI()
	if n := c.rows("CID-1"); n != 0 {
		t.Fatalf("the CI refresh stored %d rows of CID-1 from a part past its due, want none", n)
	}
	before := c.changes("CID-1")
	c.refresh(ciDue)
	if after := c.changes("CID-1"); after <= before {
		t.Fatalf("the CI due refresh left CID-1's changes at %d, want it marked changed", after)
	}
	c.refreshParts()
	c.refreshCI()
	if n := c.rows("CID-1"); n != 1 {
		t.Fatalf("after its part was computed again the CI refresh stored %d rows of CID-1, want 1 (parts state %q)", n, c.state("CID-1"))
	}
	c.storedIsOneRead("CID-1")
}

// A part computed again after its open job ended has no due, and the due of its older computation
// does not come back once it passes. Issue CIN-1 as CID-1 above, one job of its first head open in a
// run in progress, with both budgets cut to 8, its parts ready. The job and its run then end: that
// part's inputs change, and a parts run computes it again, with no due. Once the older computation's
// due passes, the issue still reads ready to publish, and the CI refresh publishes it, equal to one
// read of it. Controls: the part's older computation has a due and its newest none, and the due of
// the computation that argMax reads over the stored rows alone has passed.
func TestAPartComputedAgainAfterItsJobEndedKeepsNoOlderDue(t *testing.T) {
	c := newCIParts(t, ciRefresh, ciPartsRefresh)
	c.pullRequest("CIN", 1, ciHead{jobs: 5, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.openJob("CIN", 1, 0, 77, 900000077, true)
	c.credit("CIN", 701, "CIN-1", 9101)
	c.mark("CIN-1")
	c.budget(8, ciRefresh, ciPartsRefresh)
	c.computeParts("CIN-1", 2)
	sha := headSHA("CIN", 1, 0)
	c.exec("the open job ends", "INSERT INTO events.ci_jobs_by_head (repository, head_sha, job_id, run_id, run_attempt, action_rank, status, "+
		"conclusion, name, created_at, started_at, completed_at, received_at) VALUES ('acme/cin', '"+sha+"', 77, 900000077, 1, 4, 'completed', "+
		"'success', 'open', now64(3) - INTERVAL 61 MINUTE, now64(3) - INTERVAL 60 MINUTE, now64(3) - INTERVAL 2 MINUTE, now64(3))")
	c.exec("its run ends", "INSERT INTO events.ci_runs_by_head (repository, head_sha, run_id, run_attempt, action_rank, status, conclusion, name, "+
		"created_at, run_started_at, updated_at, received_at) VALUES ('acme/cin', '"+sha+"', 900000077, 1, 3, 'completed', 'success', 'CI open', "+
		"now64(3) - INTERVAL 62 MINUTE, now64(3) - INTERVAL 61 MINUTE, now64(3) - INTERVAL 1 MINUTE, now64(3))")
	if got := c.state("CIN-1"); !strings.HasPrefix(got, "parts stale") {
		t.Fatalf("after its open job ended CIN-1's parts state is %q, want parts stale", got)
	}
	c.mark("CIN-1")
	c.refreshParts()
	const dues = "SELECT toString(groupArray(due IS NOT NULL)) FROM (SELECT computed_at, any(due) AS due FROM events.issue_ci_parts " +
		"WHERE issue_key = 'CIN-1' AND part = (SELECT part FROM events.issue_ci_parts WHERE issue_key = 'CIN-1' AND due IS NOT NULL LIMIT 1) " +
		"GROUP BY computed_at ORDER BY computed_at)"
	if got := c.query(dues); got != "[1,0]" {
		t.Fatalf("control: the job's part has computations with a due %s, oldest first, want [1,0]: one with the job open and one after it ended", got)
	}
	c.passDue("CIN-1", true, false)
	if got := count(t, c.store, "SELECT countIf(d <= now64(3, 'UTC')) FROM (SELECT argMax(due, computed_at) AS d FROM events.issue_ci_parts "+
		"WHERE issue_key = 'CIN-1' AND part_count > 0 GROUP BY part)"); got != 1 {
		t.Fatalf("control: argMax over CIN-1's stored dues, which passes a NULL by, gives %d parts past their due, want the job's part", got)
	}
	if got := c.state("CIN-1"); !strings.HasPrefix(got, "ready to publish") {
		t.Fatalf("with the due of the job's older computation past, CIN-1's parts state is %q, want ready to publish: its newest computation has no due", got)
	}
	c.refreshCI()
	if n := c.rows("CIN-1"); n != 1 {
		t.Fatalf("the CI refresh stored %d rows of CIN-1, want 1 (parts state %q)", n, c.state("CIN-1"))
	}
	c.storedIsOneRead("CIN-1")
}

// An issue whose parts are stale is marked changed again only while it still weighs more than the run
// budget. Issue CIE-1 of pull requests A (one head of 5 jobs) and B (one head of 6 jobs), with the
// parts and due budgets cut to 8: its parts are computed, then a late job on A's head makes A's part
// stale. Control: the CI due refresh marks the issue changed, since it weighs 14. B's credit is then
// taken back, so it weighs 7, at most the budget, and its parts stay stale: the same refresh leaves it,
// because no parts run takes an issue that light and each mark would give it a batch and no part back.
func TestAStaleIssueUnderTheRunBudgetIsNotMarkedChangedAgain(t *testing.T) {
	c := newCIParts(t, ciPartsRefresh, ciDue)
	c.pullRequest("CIE", 1, ciHead{jobs: 5, hour: 1})
	c.pullRequest("CIE", 2, ciHead{jobs: 6, hour: 2})
	c.credit("CIE", 701, "CIE-1", 9101)
	c.credit("CIE", 702, "CIE-1", 9102)
	c.mark("CIE-1")
	c.budget(8, ciPartsRefresh, ciDue)
	c.computeParts("CIE-1", 2)
	c.lateJob("CIE", 1, 0, 9001)
	if got := c.state("CIE-1"); !strings.HasPrefix(got, "parts stale") {
		t.Fatalf("control: with a late job on one head CIE-1's parts state is %q, want parts stale", got)
	}
	before := c.changes("CIE-1")
	c.refresh(ciDue)
	if after := c.changes("CIE-1"); after <= before {
		t.Fatalf("control: the CI due refresh left CIE-1's changes at %d, want it marked changed while it is heavier than the run budget with a stale part", after)
	}
	c.credit("CIE", 702, "", 9103)
	if got := c.state("CIE-1"); !strings.HasPrefix(got, "parts stale") {
		t.Fatalf("with B's credit taken back CIE-1's parts state is %q, want parts stale", got)
	}
	before = c.changes("CIE-1")
	c.refresh(ciDue)
	if after := c.changes("CIE-1"); after != before {
		t.Errorf("the CI due refresh marked CIE-1 changed again (%d changes, was %d): it weighs at most the run budget now, so no parts run takes it and each mark gives it a batch alone (parts state %q)", after, before, c.state("CIE-1"))
	}
}

// A published issue's row past its ci_due is not stored again as covered. Issue CIT-1 as CID-1 above is
// published, covered. Then the due of its open job's part and its row's ci_due pass, and it is marked
// changed: the next CI run stores no row of it, so it reads as not covered; a parts run computes the
// part again and the CI refresh publishes the issue again, equal to one read of it. Control: the
// published row has a ci_due.
func TestARowPastItsDueIsNotStoredAgain(t *testing.T) {
	c := newCIParts(t, ciRefresh, ciPartsRefresh)
	c.pullRequest("CIT", 1, ciHead{jobs: 5, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.openJob("CIT", 1, 0, 77, 900000077, true)
	c.credit("CIT", 701, "CIT-1", 9101)
	c.mark("CIT-1")
	c.budget(8, ciRefresh, ciPartsRefresh)
	c.computeParts("CIT-1", 2)
	c.refreshCI()
	if rows, covered := c.rows("CIT-1"), c.covered("CIT"); rows != 1 || covered != 1 {
		t.Fatalf("CIT-1's publish stored %d rows and %d issues are covered, want 1 and 1", rows, covered)
	}
	if got := c.query("SELECT toString(ci_due) FROM events.issue_ci_rows FINAL WHERE issue_key = 'CIT-1'"); got == `\N` {
		t.Fatalf("control: CIT-1's published row has no ci_due")
	}
	c.passDue("CIT-1", true, true)
	at := c.computedAt("CIT-1")
	c.mark("CIT-1")
	c.refreshCI()
	if got := c.computedAt("CIT-1"); got != at {
		t.Errorf("the CI refresh stored CIT-1's row past its ci_due again at %s, want its row of %s alone", got, at)
	}
	if got := c.covered("CIT"); got != 0 {
		t.Errorf("with its row past its ci_due %d issues of CIT are covered, want none", got)
	}
	c.refreshParts()
	c.refreshCI()
	if n := c.rows("CIT-1"); n != 2 {
		t.Fatalf("after its part was computed again CIT-1 has %d rows, want 2 (parts state %q)", n, c.state("CIT-1"))
	}
	c.storedIsOneRead("CIT-1")
}

// A workflow_run marker, a delivery too large to store, of a run that has no run row changes the state
// of that run's jobs, and so the fingerprint of their part. Issue CIK-1 of two heads of 6 jobs, one more
// job of its first head open in a run with no run row, with both budgets cut to 8. Once its parts are
// ready a completed marker of the run arrives: the next parts run computes that part again, and the CI
// refresh publishes the issue equal to one read of it. Control: the marker changes one read of it.
func TestARunMarkerOfAJobsRunComputesItsPartAgain(t *testing.T) {
	c := newCIParts(t, ciRefresh, ciPartsRefresh)
	const run = 987654321
	c.pullRequest("CIK", 1, ciHead{jobs: 6, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.openJob("CIK", 1, 0, 77, run, false)
	c.credit("CIK", 701, "CIK-1", 9101)
	c.mark("CIK-1")
	c.budget(8, ciRefresh, ciPartsRefresh)
	c.computeParts("CIK-1", 2)
	oneRead := ciRowsOneRead(t, c.main, []string{"CIK-1"})
	before := c.query(oneRead)
	c.exec("a run's marker", fmt.Sprintf("INSERT INTO events.ci_markers (repository, delivery_id, event, object_id, action, head_sha, body_bytes, "+
		"reason, received_at, project_key, written_at) VALUES ('acme/cik', 'marker-CIK', 'workflow_run', %d, 'completed', '', 30000000, "+
		"'too large', now64(3), '', now64(3))", run))
	if c.query(oneRead) == before {
		t.Fatalf("control: the run's marker left one read of CIK-1 as it was:\n%s", before)
	}
	c.mark("CIK-1")
	c.refreshParts()
	c.refreshCI()
	if n := c.rows("CIK-1"); n != 1 {
		t.Fatalf("the CI refresh stored %d rows of CIK-1, want 1 (parts state %q)", n, c.state("CIK-1"))
	}
	c.storedIsOneRead("CIK-1")
}

// A run of the parts refresh on an empty store leaves no mark, so a backup restored into that store
// after it keeps its place in the queue. Issue CIR-1 of two heads of 7 rows comes after such a run with
// a change an hour old, as a restore brings it, with the parts refresh's budget cut to 8: the next run
// computes one of its parts.
func TestAPartsRunOfAnEmptyStorePassesNoRestoredChange(t *testing.T) {
	c := newCIParts(t, ciPartsRefresh)
	c.refreshParts()
	if n := count(t, c.store, "SELECT count() FROM events.issue_ci_parts"); n != 0 {
		t.Errorf("a parts run of an empty store stored %d rows, want none", n)
	}
	c.issue("CIR", 1, ciHead{jobs: 6, hour: 1}, ciHead{jobs: 6, hour: 2})
	c.exec("a restored change", "INSERT INTO events.timeline_changes (changed_at, project, issue_key) VALUES (now64(3, 'UTC') - INTERVAL 1 HOUR, 'CIR', 'CIR-1')")
	c.budget(8, ciPartsRefresh)
	c.refreshParts()
	if got := c.computations("CIR-1"); got != "[1]" {
		t.Errorf("the parts run after the restored change computed CIR-1's parts %s times, want one part once", got)
	}
}
