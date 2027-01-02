package telemetry_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// The fixture of Dispatch's reads: two projects, DR marked public and DH private, whose boot
// snapshot names their repositories (DR acme/app, acme/lib and acme/shared; DH acme/secret and
// acme/shared, so acme/shared is a private project's repository too), with every time set by hand
// so each number below is a hand count. The window is 2026-12-14 to 2026-12-21.
//
//   - Stored timelines (events.issue_timeline_rows, as the refresh writes them): DR-1, a feature
//     still open, its tester sent back once and visiting again now; DR-2, a bug done, its reviewer
//     sent back once; DH-1, a bug done.
//   - CI rows of DR's repositories, each run attempt and job with the rows of its earlier actions
//     too: runs that succeeded, failed, timed out, were cancelled or skipped, a run still in
//     progress, a run attempted twice, and a run and a job before the window; and DH's run and job.
//   - Pull requests credited to DR's issues: acme/app#7 (opened 12-15 08:00, merged 10:00),
//     acme/app#8 (opened 12-14 08:00, a later copy of that opening, merged 12-16 08:00),
//     acme/shared#3 (opened 12-17 08:00, merged 09:00), acme/app#9 merged before the window and
//     acme/app#10 not merged; and DH's acme/secret#5.
const (
	readsProject  = "DR"
	hiddenProject = "DH"
)

var (
	readsSince = time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	readsUntil = time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
)

// readsWindow is the fixture's window as a parameterized view's since and until arguments.
const readsWindow = "since = '2026-12-14 00:00:00', until = '2026-12-21 00:00:00'"

// at is a fixture time, "12-15 08:00", as ClickHouse reads a DateTime64(3, 'UTC').
func at(when string) string { return "2026-" + when + ":00" }

// fixtureTime is a fixture time as Go reads it.
func fixtureTime(t *testing.T, when string) time.Time {
	t.Helper()
	parsed, err := time.ParseInLocation("2006-01-02 15:04:05", at(when), time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

// visit is one element of a stored row's visits: a visit of stage, numbered, from started to ended
// (still open where ended is empty), sent back by returnRow where it is not empty. Each element the
// views read is named; ClickHouse fills the others with their defaults.
func visit(t *testing.T, issueType, stage string, number int, started, ended, returnRow string) map[string]any {
	t.Helper()
	element := map[string]any{"issue_type": issueType, "stage": stage, "visit": number, "started_at": at(started), "return_row": returnRow}
	if ended == "" {
		element["open"] = 1
	} else {
		element["ended_at"], element["minutes"] = at(ended), fixtureTime(t, ended).Sub(fixtureTime(t, started)).Minutes()
	}
	return element
}

// segment is one element of a stored row's segments, from from to to, open where it runs to now.
func segment(t *testing.T, issueType string, position int, kind, name, from, to string, open bool) map[string]any {
	t.Helper()
	return map[string]any{"issue_type": issueType, "position": position, "kind": kind, "segment": name, "from_at": at(from), "to_at": at(to),
		"minutes": fixtureTime(t, to).Sub(fixtureTime(t, from)).Minutes(), "open": map[bool]int{false: 0, true: 1}[open]}
}

func storedPull(repo string, number int, opened, merged string) map[string]any {
	element := map[string]any{"repo": repo, "number": number, "opened_at": at(opened)}
	if merged != "" {
		element["merged_at"] = at(merged)
	}
	return element
}

// readsStore is a migrated store holding the fixture, its timeline refreshes held so that no
// refresh writes the stored rows again, and a reader of it as legion_dispatch_reader, Dispatch's
// login.
func readsStore(t *testing.T) (*telemetrytest.Store, *telemetry.Reader) {
	t.Helper()
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.MigrateSchema(t)
	store.GrantReaders(t)
	holdTimelineRefreshes(t, store)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: readsProject, Visibility: model.ProjectPublic, EventID: 1, Repositories: []string{"acme/app", "acme/lib", "acme/shared"}},
		{Project: hiddenProject, Visibility: model.ProjectPrivate, EventID: 1, Repositories: []string{"acme/secret", "acme/shared"}},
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

	type storedRow struct {
		Project      string           `json:"project"`
		IssueKey     string           `json:"issue_key"`
		Visits       []map[string]any `json:"visits"`
		Segments     []map[string]any `json:"segments"`
		Life         map[string]any   `json:"life"`
		PullRequests []map[string]any `json:"pull_requests"`
		ComputedAt   string           `json:"computed_at"`
	}
	rows := []storedRow{
		{Project: readsProject, IssueKey: "DR-1", ComputedAt: at("12-15 11:00"),
			Life: map[string]any{"issue_type": "feature", "filed_at": at("12-15 08:00"), "done_at": nil},
			Visits: []map[string]any{
				visit(t, "feature", "architect", 1, "12-15 08:00", "12-15 08:30", ""),
				visit(t, "feature", "implementer", 1, "12-15 08:40", "12-15 09:30", ""),
				visit(t, "feature", "tester", 1, "12-15 09:30", "12-15 10:00", "B6"),
				visit(t, "feature", "implementer", 2, "12-15 10:00", "12-15 10:45", ""),
				visit(t, "feature", "tester", 2, "12-15 10:45", "", ""),
			},
			Segments: []map[string]any{
				segment(t, "feature", 1, "stage", "architect", "12-15 08:00", "12-15 08:30", false),
				segment(t, "feature", 2, "wait", "on a person", "12-15 08:30", "12-15 08:40", false),
				segment(t, "feature", 3, "stage", "implementer", "12-15 08:40", "12-15 09:30", false),
				segment(t, "feature", 4, "stage", "tester", "12-15 09:30", "12-15 10:00", false),
				segment(t, "feature", 5, "stage", "implementer", "12-15 10:00", "12-15 10:45", false),
				segment(t, "feature", 6, "stage", "tester", "12-15 10:45", "12-15 11:00", true),
			},
			PullRequests: []map[string]any{storedPull("acme/app", 7, "12-15 08:00", "12-15 10:00"), storedPull("acme/app", 9, "12-12 08:00", "12-13 08:00")}},
		{Project: readsProject, IssueKey: "DR-2", ComputedAt: at("12-16 11:05"),
			Life: map[string]any{"issue_type": "bug", "filed_at": at("12-16 09:00"), "done_at": at("12-16 11:00")},
			Visits: []map[string]any{
				visit(t, "bug", "implementer", 1, "12-16 09:00", "12-16 10:00", ""),
				visit(t, "bug", "reviewer", 1, "12-16 10:00", "12-16 10:20", "R1"),
				visit(t, "bug", "implementer", 2, "12-16 10:20", "12-16 10:50", ""),
				visit(t, "bug", "reviewer", 2, "12-16 10:50", "12-16 11:00", ""),
			},
			Segments: []map[string]any{
				segment(t, "bug", 1, "stage", "implementer", "12-16 09:00", "12-16 10:00", false),
				segment(t, "bug", 2, "stage", "reviewer", "12-16 10:00", "12-16 10:20", false),
				segment(t, "bug", 3, "stage", "implementer", "12-16 10:20", "12-16 10:50", false),
				segment(t, "bug", 4, "stage", "reviewer", "12-16 10:50", "12-16 11:00", false),
			},
			PullRequests: []map[string]any{storedPull("acme/app", 8, "12-14 08:00", "12-16 08:00"), storedPull("acme/shared", 3, "12-17 08:00", "12-17 09:00"),
				storedPull("acme/app", 10, "12-16 08:00", "")}},
		{Project: hiddenProject, IssueKey: "DH-1", ComputedAt: at("12-15 10:05"),
			Life:         map[string]any{"issue_type": "bug", "filed_at": at("12-15 09:00"), "done_at": at("12-15 10:00")},
			Visits:       []map[string]any{visit(t, "bug", "implementer", 1, "12-15 09:00", "12-15 10:00", "")},
			Segments:     []map[string]any{segment(t, "bug", 1, "stage", "implementer", "12-15 09:00", "12-15 10:00", false)},
			PullRequests: []map[string]any{storedPull("acme/secret", 5, "12-15 09:00", "12-15 11:00")}},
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
	exec("INSERT INTO events.issue_timeline_rows (project, issue_key, visits, segments, life, pull_requests, computed_at) FORMAT JSONEachRow\n" + stored.String())

	// Each run attempt's rows: its repository, id, attempt, action (with its rank), conclusion,
	// workflow, event, start and end.
	exec(`INSERT INTO events.ci_runs (repository, run_id, run_attempt, action, action_rank, conclusion, name, event, run_started_at, updated_at, received_at, written_at) VALUES
    ('acme/app', 100, 1, 'completed', 3, 'success', 'CI', 'pull_request', '2026-12-13 23:00:00', '2026-12-13 23:10:00', now64(3), now64(3)),
    ('acme/app', 101, 1, 'requested', 1, '', 'CI', 'pull_request', '2026-12-15 10:00:00', '2026-12-15 10:00:00', now64(3), now64(3)),
    ('acme/app', 101, 1, 'completed', 3, 'success', 'CI', 'pull_request', '2026-12-15 10:00:00', '2026-12-15 10:10:00', now64(3), now64(3)),
    ('acme/app', 102, 1, 'in_progress', 2, '', 'CI', 'pull_request', '2026-12-15 12:00:00', '2026-12-15 12:01:00', now64(3), now64(3)),
    ('acme/app', 102, 1, 'completed', 3, 'failure', 'CI', 'pull_request', '2026-12-15 12:00:00', '2026-12-15 12:30:00', now64(3), now64(3)),
    ('acme/app', 102, 2, 'completed', 3, 'success', 'CI', 'pull_request', '2026-12-16 11:00:00', '2026-12-16 11:20:00', now64(3), now64(3)),
    ('acme/app', 103, 1, 'completed', 3, 'cancelled', 'CI', 'pull_request', '2026-12-16 09:00:00', '2026-12-16 09:05:00', now64(3), now64(3)),
    ('acme/app', 104, 1, 'in_progress', 2, '', 'CI', 'pull_request', '2026-12-16 10:00:00', '2026-12-16 10:01:00', now64(3), now64(3)),
    ('acme/app', 105, 1, 'completed', 3, 'timed_out', 'CI', 'pull_request', '2026-12-16 13:00:00', '2026-12-16 14:00:00', now64(3), now64(3)),
    ('acme/app', 106, 1, 'completed', 3, 'skipped', 'CI', 'pull_request', '2026-12-16 15:00:00', '2026-12-16 15:00:01', now64(3), now64(3)),
    ('acme/lib', 201, 1, 'completed', 3, 'success', 'Lint', 'push', '2026-12-15 08:00:00', '2026-12-15 08:04:00', now64(3), now64(3)),
    ('acme/shared', 401, 1, 'completed', 3, 'success', 'Deploy', 'push', '2026-12-17 09:00:00', '2026-12-17 09:15:00', now64(3), now64(3)),
    ('acme/secret', 301, 1, 'completed', 3, 'success', 'CI', 'push', '2026-12-15 09:00:00', '2026-12-15 09:10:00', now64(3), now64(3)),
    ('other/none', 501, 1, 'completed', 3, 'failure', 'CI', 'push', '2026-12-15 09:00:00', '2026-12-15 09:10:00', now64(3), now64(3))`)
	// Each job's rows: its repository, run, attempt, id, action (with its rank), conclusion, name,
	// workflow, start and completion.
	exec(`INSERT INTO events.ci_jobs (repository, run_id, run_attempt, job_id, action, action_rank, conclusion, name, workflow_name, started_at, completed_at, received_at, written_at) VALUES
    ('acme/app', 100, 1, 999, 'completed', 4, 'failure', 'build', 'CI', '2026-12-13 23:01:00', '2026-12-13 23:30:00', now64(3), now64(3)),
    ('acme/app', 101, 1, 1001, 'queued', 1, '', 'build', 'CI', NULL, NULL, now64(3), now64(3)),
    ('acme/app', 101, 1, 1001, 'completed', 4, 'success', 'build', 'CI', '2026-12-15 10:01:00', '2026-12-15 10:05:00', now64(3), now64(3)),
    ('acme/app', 102, 1, 1002, 'completed', 4, 'failure', 'build', 'CI', '2026-12-15 12:01:00', '2026-12-15 12:21:00', now64(3), now64(3)),
    ('acme/app', 102, 1, 1003, 'in_progress', 3, '', 'test', 'CI', '2026-12-15 12:01:00', NULL, now64(3), now64(3)),
    ('acme/app', 102, 1, 1003, 'completed', 4, 'failure', 'test', 'CI', '2026-12-15 12:01:00', '2026-12-15 12:29:00', now64(3), now64(3)),
    ('acme/app', 102, 2, 1004, 'completed', 4, 'success', 'build', 'CI', '2026-12-16 11:01:00', '2026-12-16 11:07:00', now64(3), now64(3)),
    ('acme/app', 103, 1, 1006, 'completed', 4, 'cancelled', 'test', 'CI', '2026-12-16 09:01:00', '2026-12-16 09:04:00', now64(3), now64(3)),
    ('acme/app', 104, 1, 1007, 'in_progress', 3, '', 'build', 'CI', '2026-12-16 10:01:00', NULL, now64(3), now64(3)),
    ('acme/app', 105, 1, 1005, 'completed', 4, 'timed_out', 'build', 'CI', '2026-12-16 13:00:00', '2026-12-16 14:00:00', now64(3), now64(3)),
    ('acme/lib', 201, 1, 2001, 'completed', 4, 'success', 'lint', 'Lint', '2026-12-15 08:00:00', '2026-12-15 08:03:00', now64(3), now64(3)),
    ('acme/shared', 401, 1, 4001, 'completed', 4, 'success', 'deploy', 'Deploy', '2026-12-17 09:01:00', '2026-12-17 09:11:00', now64(3), now64(3)),
    ('acme/secret', 301, 1, 3001, 'completed', 4, 'failure', 'build', 'CI', '2026-12-15 09:01:00', '2026-12-15 09:09:00', now64(3), now64(3))`)

	// The credits, as Dispatch writes them, and GitHub's deliveries of the credited pull requests.
	for i, credit := range []struct {
		project, issue, repo string
		number               int
	}{
		{readsProject, "DR-1", "acme/app", 7}, {readsProject, "DR-2", "acme/app", 8}, {readsProject, "DR-2", "acme/shared", 3},
		{readsProject, "DR-1", "acme/app", 9}, {readsProject, "DR-2", "acme/app", 10}, {hiddenProject, "DH-1", "acme/secret", 5},
	} {
		dispatchRow(t, store, liveEvents, 9600001+i, "issue.pull_request_attribution_changed", credit.project, credit.issue, at("12-13 07:00"),
			fmt.Sprintf(`{"repo":%q,"number":%d,"from":"","to":%q}`, credit.repo, credit.number, credit.issue))
	}
	var deliveries []string
	deliver := func(factKey, repo string, number int, action, received, payload string) {
		deliveries = append(deliveries, fmt.Sprintf("('%s', '%s', '', '%s', 'pr', '%s', %d, '%s', '%s', '', '', now64(3))", factKey, factKey, repo, action, number, at(received), payload))
	}
	opened, merged := `{"state":"open"}`, func(when string) string {
		return `{"state":"closed","merged":"true","merged_at":"` + strings.Replace(at(when), " ", "T", 1) + `Z"}`
	}
	deliver("o7", "acme/app", 7, "opened", "12-15 08:00", opened)
	// The merge is dated by its merged_at, not by its delivery a minute later.
	deliver("m7", "acme/app", 7, "closed", "12-15 10:01", merged("12-15 10:00"))
	deliver("o8", "acme/app", 8, "opened", "12-14 08:00", opened)
	// A later copy of the same delivery: the earliest copy dates the opening.
	deliver("o8", "acme/app", 8, "opened", "12-14 09:00", opened)
	deliver("m8", "acme/app", 8, "closed", "12-16 08:00", merged("12-16 08:00"))
	deliver("o3", "acme/shared", 3, "opened", "12-17 08:00", opened)
	deliver("m3", "acme/shared", 3, "closed", "12-17 09:00", merged("12-17 09:00"))
	deliver("o9", "acme/app", 9, "opened", "12-12 08:00", opened)
	deliver("m9", "acme/app", 9, "closed", "12-13 08:00", merged("12-13 08:00"))
	deliver("o10", "acme/app", 10, "opened", "12-16 08:00", opened)
	deliver("o5", "acme/secret", 5, "opened", "12-15 09:00", opened)
	deliver("m5", "acme/secret", 5, "closed", "12-15 11:00", merged("12-15 11:00"))
	exec("INSERT INTO events.github_deliveries (fact_key, delivery_id, event_id, repository, kind, action, number, received_at, payload, subject, project_key, written_at) VALUES " +
		strings.Join(deliveries, ", "))
	return store, telemetry.NewReader(telemetry.Config{URL: store.URL, Read: telemetrytest.DispatchReader})
}

// figure is a number as the tests below write it: rounded to a tenth, NULL for none.
func figure[N float64 | uint64](value *N) string {
	if value == nil {
		return "NULL"
	}
	return strconv.FormatFloat(math.Round(float64(*value)*10)/10, 'f', -1, 64)
}

// moment is a time as the tests below write it, NULL for none.
func moment(value *time.Time) string {
	if value == nil {
		return "NULL"
	}
	return value.UTC().Format("01-02 15:04")
}

func TestDispatchReads(t *testing.T) {
	store, reader := readsStore(t)
	t.Run("TestDispatchsIssueFiguresAreEachIssuesStoredSegmentsAndVisits", func(t *testing.T) {
		dispatchIssueFigures(t, reader)
	})
	t.Run("TestTheProjectCIViewsCountEachRunAndJobByItsNewestAction", func(t *testing.T) {
		dispatchProjectCIViews(t, reader)
	})
	t.Run("TestTheLeadTimesRunFromEachCreditedPullRequestsOpeningToItsMerge", func(t *testing.T) {
		dispatchLeadTimes(t, reader)
	})
	t.Run("TestLegionReaderReadsNoDispatchNumberOfAPrivateProject", func(t *testing.T) {
		dispatchPublicReads(t, store)
	})
	t.Run("TestALimitedMembersBoardReadsNoNumberOfAHiddenProject", func(t *testing.T) {
		dispatchHiddenBoard(t, reader)
	})
	t.Run("TestTheBoardReadWithoutTheViewersFilterFindsTheHiddenProjectsNumbers", func(t *testing.T) {
		dispatchHiddenBoardWithoutFilter(t, reader)
	})
	t.Run("TestAStagesMinutesCountAnInstantThatItsVisitsShareOnce", func(t *testing.T) {
		dispatchStageMinutes(t, store, reader)
	})
}

// Each issue's figures, as Dispatch's board reads them, are its stored segments by kind and name
// and its stored visits by stage (events.issue_segment_figures, events.issue_stage_figures): DR-1's
// tester has two segments, the second open, which runs to now at the read; two visits, one sent
// back, one a repeat, and one open since 10:45; DR-2's reviewer has two visits, the first sent back,
// the second a repeat of 10 minutes. An issue the read does not name gives no row.
func dispatchIssueFigures(t *testing.T, reader *telemetry.Reader) {
	scope := telemetry.Scope{Project: readsProject, Visible: []string{readsProject}}
	since := time.Since(fixtureTime(t, "12-15 10:45")).Minutes()
	segments, err := reader.IssueSegments(t.Context(), scope, []string{"DR-1", "DR-2"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, row := range segments {
		minutes := figure(row.Minutes)
		if row.Open == 1 && row.Minutes != nil {
			// The open segment's minutes run to now: its first 30 minutes and the open one's time.
			if open := *row.Minutes - 30; open < since || open > since+10 {
				t.Errorf("%s's %s %s minutes = %v, want 30 and the %v minutes since 10:45 at the read", row.IssueKey, row.Kind, row.Segment, *row.Minutes, since)
			}
			minutes = "to now"
		}
		got = append(got, fmt.Sprintf("%s %s %s %s %d %s %d %s", row.IssueKey, row.IssueType, row.Kind, row.Segment, row.Segments, minutes, row.Open, moment(row.ComputedAt)))
	}
	want := []string{
		"DR-1 feature stage architect 1 30 0 12-15 11:00",
		"DR-1 feature stage implementer 2 95 0 12-15 11:00",
		"DR-1 feature stage tester 2 to now 1 12-15 11:00",
		"DR-1 feature wait on a person 1 10 0 12-15 11:00",
		"DR-2 bug stage implementer 2 90 0 12-16 11:05",
		"DR-2 bug stage reviewer 2 30 0 12-16 11:05",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events.issue_segment_figures of DR-1 and DR-2 gives\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	stages, err := reader.IssueStages(t.Context(), scope, []string{"DR-1", "DR-2"})
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, row := range stages {
		got = append(got, fmt.Sprintf("%s %s %s %d %d %s %d %d %s %s %s", row.IssueKey, row.IssueType, row.Stage, row.Visits, row.OpenVisits, figure(row.Minutes),
			row.SendBacks, row.RepeatVisits, figure(row.RepeatMinutes), moment(row.OpenSince), moment(row.ComputedAt)))
	}
	want = []string{
		"DR-1 feature architect 1 0 30 0 0 0 NULL 12-15 11:00",
		"DR-1 feature implementer 2 0 95 0 1 45 NULL 12-15 11:00",
		"DR-1 feature tester 2 1 30 1 1 0 12-15 10:45 12-15 11:00",
		"DR-2 bug implementer 2 0 90 0 1 30 NULL 12-16 11:05",
		"DR-2 bug reviewer 2 0 30 1 1 10 NULL 12-16 11:05",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events.issue_stage_figures of DR-1 and DR-2 gives\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	if only, err := reader.IssueStages(t.Context(), scope, []string{"DR-2"}); err != nil || len(only) != 2 {
		t.Errorf("events.issue_stage_figures of DR-2 alone gives %d rows (%v), want its 2 stages", len(only), err)
	}
}

// The project CI views count each run attempt and each job once, by its newest row, and only once
// it completed: success, failure (failure and timed_out), cancelled, and a skipped run in the
// totals alone; each attempt of a run is a run; a run still in progress, a run before the window
// and a repository the project's snapshot does not name count nowhere. Runs give a row for each day
// of their starts and one for the window; jobs one for each workflow and job name, with the newest
// failure and its run.
func dispatchProjectCIViews(t *testing.T, reader *telemetry.Reader) {
	scope := telemetry.Scope{Project: readsProject, Visible: []string{readsProject, hiddenProject}}
	runs, err := reader.CIRuns(t.Context(), scope, readsSince, readsUntil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, row := range runs {
		got = append(got, fmt.Sprintf("%s %s %s %s %s %d %d %d %d %s %s %s", row.Period, row.PeriodStart, row.Repository, row.Workflow, row.Event,
			row.Runs, row.Success, row.Failure, row.Cancelled, figure(row.SuccessRate), figure(row.P50Minutes), figure(row.P90Minutes)))
	}
	want := []string{
		"day 2026-12-15 acme/app CI pull_request 2 1 1 0 0.5 20 28",
		"day 2026-12-15 acme/lib Lint push 1 1 0 0 1 4 4",
		"day 2026-12-16 acme/app CI pull_request 4 1 1 1 0.5 40 56",
		"day 2026-12-17 acme/shared Deploy push 1 1 0 0 1 15 15",
		"window 2026-12-14 acme/app CI pull_request 6 2 2 1 0.5 25 51",
		"window 2026-12-14 acme/lib Lint push 1 1 0 0 1 4 4",
		"window 2026-12-14 acme/shared Deploy push 1 1 0 0 1 15 15",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events.project_ci_runs of DR gives\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	jobs, err := reader.CIJobs(t.Context(), scope, readsSince, readsUntil)
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, row := range jobs {
		got = append(got, fmt.Sprintf("%s %s %s %d %d %d %d %s %s %s %s", row.Repository, row.Workflow, row.Job, row.Results, row.Success, row.Failure, row.Cancelled,
			figure(row.P50Minutes), figure(row.P90Minutes), moment(row.LastFailedAt), figure(row.LastFailedRunID)))
	}
	want = []string{
		"acme/app CI build 4 2 2 0 13 48 12-16 14:00 105",
		"acme/app CI test 2 0 1 1 28 28 12-15 12:29 102",
		"acme/lib Lint lint 1 1 0 0 3 3 NULL NULL",
		"acme/shared Deploy deploy 1 1 0 0 10 10 NULL NULL",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events.project_ci_jobs of DR gives\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The lead times run from each pull request credited to the project's issues to its merge, as
// events.issue_pull_requests dates them: the opening by its earliest copy, the merge by its
// merged_at; a pull request merged before the window or not merged counts nowhere, and another
// project's pull request is not the project's. A row for each merge day and one for the window.
func dispatchLeadTimes(t *testing.T, reader *telemetry.Reader) {
	rows, err := reader.LeadTimes(t.Context(), telemetry.Scope{Project: readsProject, Visible: []string{readsProject}}, readsSince, readsUntil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, row := range rows {
		got = append(got, fmt.Sprintf("%s %s %s %d %s %s %s", row.Project, row.Period, row.PeriodStart, row.Merged, figure(row.P50Minutes), figure(row.P90Minutes), figure(row.MaxMinutes)))
	}
	want := []string{
		"DR day 2026-12-15 1 120 120 120",
		"DR day 2026-12-16 1 2880 2880 2880",
		"DR day 2026-12-17 1 60 60 60",
		"DR window 2026-12-14 3 120 2328 2880",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events.project_lead_times of DR gives\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// legion_reader reads Dispatch's numbers only through the views' public twins, which give no row of
// DH, a private project, and give DR's, a public project's; the CI twins and the lead times' twin
// keep out acme/shared, a repository DH names too. The control: legion_dispatch_reader reads DH's
// rows, and DR's acme/shared rows, in the views under the twins, so the twins' want of them is their
// filter's doing.
func dispatchPublicReads(t *testing.T, store *telemetrytest.Store) {
	// read counts the rows of project in view as login, those filter keeps; a project view is read
	// over the fixture's window.
	read := func(login eventstoreaccess.Login, view, project, filter string) int {
		t.Helper()
		query := "SELECT count() FROM events." + view + " WHERE project = '" + project + "'" + filter
		if strings.HasPrefix(view, "project_") {
			query = "SELECT count() FROM events." + view + "(project = '" + project + "', " + readsWindow + ") WHERE 1" + filter
		}
		rows, err := strconv.Atoi(store.Query(t, login, query))
		if err != nil {
			t.Fatalf("%s as %s: %v", query, login.User, err)
		}
		return rows
	}
	for _, view := range dispatchReadViews {
		if got := read(telemetrytest.Reader, view+"_public", hiddenProject, ""); got != 0 {
			t.Errorf("legion_reader reads %d rows of DH, a private project, in events.%s_public, want none", got, view)
		}
		if got := read(telemetrytest.Reader, view+"_public", readsProject, ""); got == 0 {
			t.Errorf("legion_reader reads no row of DR, a public project, in events.%s_public", view)
		}
		if got := read(telemetrytest.DispatchReader, view, hiddenProject, ""); got == 0 {
			t.Errorf("control: legion_dispatch_reader reads no row of DH in events.%s, so the twin's want of them proves nothing", view)
		}
	}
	for _, view := range []string{"project_ci_runs", "project_ci_jobs"} {
		if got := read(telemetrytest.Reader, view+"_public", readsProject, " AND repository = 'acme/shared'"); got != 0 {
			t.Errorf("legion_reader reads %d rows of acme/shared, a private project's repository, in events.%s_public, want none", got, view)
		}
		if got := read(telemetrytest.DispatchReader, view, readsProject, " AND repository = 'acme/shared'"); got == 0 {
			t.Errorf("control: legion_dispatch_reader reads no row of acme/shared in events.%s", view)
		}
	}
	const merged = "SELECT merged FROM events.%s(project = 'DR', " + readsWindow + ") WHERE period = 'window'"
	if got := store.Query(t, telemetrytest.Reader, fmt.Sprintf(merged, "project_lead_times_public")); got != "2" {
		t.Errorf("legion_reader reads %s pull requests of DR merged in the window, want 2: acme/shared#3 is a private project's repository's", got)
	}
	if got := store.Query(t, telemetrytest.DispatchReader, fmt.Sprintf(merged, "project_lead_times")); got != "3" {
		t.Errorf("control: legion_dispatch_reader reads %s pull requests of DR merged in the window, want 3", got)
	}
}

// hiddenProjectNumbers answers each of the board's reads (each issue's segments and stage visits,
// the project's stage stats and type summaries) that gives a number of DH, a project the viewer
// does not see, to a limited member who sees DR alone.
func hiddenProjectNumbers(t *testing.T, reader *telemetry.Reader) []string {
	t.Helper()
	return boardNumbers(t, reader, telemetry.Scope{Project: hiddenProject, Visible: []string{readsProject}}, "DH-1")
}

// boardNumbers answers each of the board's reads of scope, for issue, that gives a row, with its
// count of rows.
func boardNumbers(t *testing.T, reader *telemetry.Reader, scope telemetry.Scope, issue string) []string {
	t.Helper()
	ctx := t.Context()
	segments, err := reader.IssueSegments(ctx, scope, []string{issue})
	if err != nil {
		t.Fatal(err)
	}
	stages, err := reader.IssueStages(ctx, scope, []string{issue})
	if err != nil {
		t.Fatal(err)
	}
	stats, err := reader.StageStats(ctx, scope, readsSince, readsUntil)
	if err != nil {
		t.Fatal(err)
	}
	summaries, err := reader.TypeSummaries(ctx, scope, readsSince, readsUntil)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for read, rows := range map[string]int{"segments": len(segments), "stages": len(stages), "stage stats": len(stats), "type summaries": len(summaries)} {
		if rows > 0 {
			found = append(found, fmt.Sprintf("%s: %d rows", read, rows))
		}
	}
	return found
}

// A limited member's board reads no number of a project hidden from them: as a viewer who sees DR
// alone, the reads of DH's board (DH-1's segments and stage visits, DH's stage stats and type
// summaries) give no row, while DR's board gives a row in each read, and a viewer who sees DH reads
// DH's numbers, so DH has numbers to hide. TestTheBoardReadWithoutTheViewersFilterFindsTheHiddenProjectsNumbers
// is the control.
func dispatchHiddenBoard(t *testing.T, reader *telemetry.Reader) {
	if found := hiddenProjectNumbers(t, reader); len(found) > 0 {
		t.Errorf("a viewer who sees DR alone reads DH's board numbers: %q", found)
	}
	if found := boardNumbers(t, reader, telemetry.Scope{Project: readsProject, Visible: []string{readsProject}}, "DR-1"); len(found) != 4 {
		t.Errorf("a viewer who sees DR reads DR's board numbers in %q, want a row in each of the 4 reads", found)
	}
	if found := boardNumbers(t, reader, telemetry.Scope{Project: hiddenProject, Visible: []string{hiddenProject}}, "DH-1"); len(found) != 4 {
		t.Errorf("a viewer who sees DH reads DH's board numbers in %q, want a row in each of the 4 reads", found)
	}
}

// The control of TestALimitedMembersBoardReadsNoNumberOfAHiddenProject: with the viewer's filter
// dropped from every statement of the reader, the viewer who sees DR alone reads DH's numbers, so
// that test's check fails.
func dispatchHiddenBoardWithoutFilter(t *testing.T, reader *telemetry.Reader) {
	telemetry.DropViewerFilter(t)
	if found := hiddenProjectNumbers(t, reader); len(found) != 4 {
		t.Errorf("control: without the viewer's filter, a viewer who sees DR alone reads DH's board numbers in %q, want a row in each of the 4 reads, so the check cannot fail", found)
	}
}

func dispatchStageMinutes(t *testing.T, store *telemetrytest.Store, reader *telemetry.Reader) {
	const missing, open = -1, -2
	type span = [2]float64
	type visit struct {
		kind     string
		number   int
		from, to float64
		returned bool
	}
	numbered := func(kind string, spans ...span) []visit {
		visits := make([]visit, len(spans))
		for i, each := range spans {
			visits[i] = visit{kind: kind, number: i + 1, from: each[0], to: each[1]}
		}
		return visits
	}
	type minutes struct{ all, repeat float64 }
	cases := []struct {
		issue, stage string
		visits       []visit
		want, added  map[string]minutes
	}{
		{"DR-3", "implementer", numbered("bug", span{0, 10}, span{5, 15}, span{7, 8}, span{15, 25}, span{26, open}), map[string]minutes{"bug": {25, 15}}, map[string]minutes{"bug": {31, 21}}},
		{"DR-4", "implementer", numbered("bug", span{0, 6}, span{0, 6}, span{0, 6}), map[string]minutes{"bug": {6, 0}}, map[string]minutes{"bug": {18, 12}}},
		{"DR-5", "implementer", numbered("bug", span{10, 15}, span{0, 5}, span{5, 10}), map[string]minutes{"bug": {15, 10}}, map[string]minutes{"bug": {15, 10}}},
		{"DR-6", "implementer", numbered("bug", span{0, 1}, span{1, 2}, span{20, 22}), map[string]minutes{"bug": {4, 3}}, map[string]minutes{"bug": {4, 3}}},
		{"DR-7", "implementer", numbered("bug", span{3, open}), map[string]minutes{"bug": {0, 0}}, map[string]minutes{"bug": {0, 0}}},
		{"DR-8", "implementer", numbered("chore", span{0, 10}, span{5, 15}), map[string]minutes{"chore": {15, 5}}, map[string]minutes{"chore": {20, 10}}},
		{"DR-8", "tester", numbered("chore", span{5, 12}, span{8, 20}), map[string]minutes{"chore": {15, 8}}, map[string]minutes{"chore": {19, 12}}},
		{"DR-9", "implementer", numbered("bug", span{0, 10}, span{5, 15}), map[string]minutes{"bug": {15, 5}}, map[string]minutes{"bug": {20, 10}}},
		{"DR-10", "implementer", numbered("bug", span{missing, 8}, span{10, 20}, span{12, 25}), map[string]minutes{"bug": {15, 15}}, map[string]minutes{"bug": {23, 23}}},
		{"DR-11", "implementer", numbered("bug", span{0, 20.4 / 60}, span{10.25 / 60, 40.8 / 60}, span{40.801 / 60, 59.999 / 60}),
			map[string]minutes{"bug": {59.998 / 60, 39.598 / 60}}, map[string]minutes{"bug": {70.148 / 60, 49.748 / 60}}},
		{"DH-2", "implementer", numbered("bug", span{0, 30}, span{10, 40}), map[string]minutes{"bug": {40, 10}}, map[string]minutes{"bug": {60, 30}}},
		{"DR-12", "implementer", []visit{{"bug", 1, 0, 10, false}, {"feature", 2, 15, 25, false}},
			map[string]minutes{"bug": {10, 0}, "feature": {10, 10}}, map[string]minutes{"bug": {10, 0}, "feature": {10, 10}}},
		{"DR-13", "implementer", []visit{{"bug", 1, 0, 10, false}, {"chore", 2, 5, 15, true}, {"chore", 3, 12, 20, false}, {"chore", 4, 25, open, false}},
			map[string]minutes{"bug": {10, 0}, "chore": {15, 15}}, map[string]minutes{"bug": {10, 0}, "chore": {18, 18}}},
	}
	const layout = "2006-01-02 15:04:05.000"
	stamp := func(minutes float64) any {
		if minutes < 0 {
			return nil
		}
		return fixtureTime(t, "12-17 08:00").Add(time.Duration(math.Round(minutes*60000)) * time.Millisecond).Format(layout)
	}
	type stageKey struct{ project, issue, kind, stage string }
	type stageRow struct {
		visits, open, sendBacks, repeats uint64
		ms, repeatMs                     int64
		openSince                        string
	}
	milliseconds := func(minutes float64) int64 { return int64(math.Round(minutes * 60000)) }
	visits, issues := map[string][]map[string]any{}, map[string][]string{}
	want, added := map[stageKey]stageRow{}, map[stageKey]stageRow{}
	for _, c := range cases {
		project, _, _ := strings.Cut(c.issue, "-")
		if visits[c.issue] == nil {
			issues[project] = append(issues[project], c.issue)
		}
		counts := map[string]stageRow{}
		for _, v := range c.visits {
			element := map[string]any{"issue_type": v.kind, "stage": c.stage, "visit": v.number, "started_at": stamp(v.from), "ended_at": stamp(v.to)}
			row := counts[v.kind]
			row.visits++
			if v.number > 1 {
				row.repeats++
			}
			if v.returned {
				element["return_row"] = "Return 1: B6"
				row.sendBacks++
			}
			if v.to == open {
				element["open"] = 1
				row.open++
				if since := stamp(v.from).(string); row.openSince == "" || since < row.openSince {
					row.openSince = since
				}
			} else if v.from != missing {
				element["minutes"] = v.to - v.from
			}
			counts[v.kind] = row
			visits[c.issue] = append(visits[c.issue], element)
		}
		if len(counts) != len(c.want) || len(counts) != len(c.added) {
			t.Fatalf("%s %s has visits of %d issue types, and minutes for %d and %d", c.issue, c.stage, len(counts), len(c.want), len(c.added))
		}
		for kind, row := range counts {
			key := stageKey{project, c.issue, kind, c.stage}
			row.ms, row.repeatMs = milliseconds(c.want[kind].all), milliseconds(c.want[kind].repeat)
			want[key] = row
			row.ms, row.repeatMs = milliseconds(c.added[kind].all), milliseconds(c.added[kind].repeat)
			added[key] = row
		}
	}
	var stored strings.Builder
	for issue, list := range visits {
		project, _, _ := strings.Cut(issue, "-")
		row := map[string]any{"project": project, "issue_key": issue, "visits": list, "computed_at": at("12-17 09:00")}
		if issue == "DR-8" {
			row["segments"] = []map[string]any{segment(t, "chore", 1, "stage", "implementer", "12-17 08:00", "12-17 08:05", false),
				segment(t, "chore", 2, "stage", "tester", "12-17 08:05", "12-17 08:20", false)}
		}
		line, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		stored.Write(append(line, '\n'))
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.issue_timeline_rows (project, issue_key, visits, segments, computed_at) FORMAT JSONEachRow\n"+stored.String()); err != nil {
		t.Fatal(err)
	}

	exact := func(minutes float64) string { return strconv.FormatFloat(math.Round(minutes*1e5)/1e5, 'f', -1, 64) }
	figures := func(project, viewer string) (map[stageKey]stageRow, int) {
		t.Helper()
		stages, err := reader.IssueStages(t.Context(), telemetry.Scope{Project: project, Visible: []string{viewer}}, issues[project])
		if err != nil {
			t.Fatal(err)
		}
		served, err := json.Marshal(stages)
		if err != nil {
			t.Fatal(err)
		}
		var rows []struct {
			Project       string     `json:"project"`
			IssueKey      string     `json:"issue_key"`
			IssueType     string     `json:"issue_type"`
			Stage         string     `json:"stage"`
			Visits        uint64     `json:"visits"`
			OpenVisits    uint64     `json:"open_visits"`
			Minutes       float64    `json:"minutes"`
			SendBacks     uint64     `json:"send_backs"`
			RepeatVisits  uint64     `json:"repeat_visits"`
			RepeatMinutes float64    `json:"repeat_minutes"`
			OpenSince     *time.Time `json:"open_since"`
		}
		if err := json.Unmarshal(served, &rows); err != nil {
			t.Fatal(err)
		}
		got := map[stageKey]stageRow{}
		for _, row := range rows {
			key := stageKey{row.Project, row.IssueKey, row.IssueType, row.Stage}
			if _, twice := got[key]; twice {
				t.Errorf("the read gives the row of %v twice", key)
			}
			whole := func(minutes float64) int64 {
				if math.Abs(minutes*60000-math.Round(minutes*60000)) > 1e-6 {
					t.Errorf("%v: %v minutes are not a whole number of milliseconds", key, minutes)
				}
				return milliseconds(minutes)
			}
			since := ""
			if row.OpenSince != nil {
				since = row.OpenSince.UTC().Format(layout)
			}
			got[key] = stageRow{row.Visits, row.OpenVisits, row.SendBacks, row.RepeatVisits, whole(row.Minutes), whole(row.RepeatMinutes), since}
		}
		return got, len(rows)
	}
	requireFigures := func(what string, want map[stageKey]stageRow) {
		t.Helper()
		got, count := figures(readsProject, readsProject)
		hidden, hiddenCount := figures(hiddenProject, hiddenProject)
		maps.Copy(got, hidden)
		if !maps.Equal(got, want) {
			t.Errorf("%s gives\n%v\nwant\n%v", what, got, want)
		}
		if count+hiddenCount != len(want) {
			t.Errorf("%s gives %d rows, want %d", what, count+hiddenCount, len(want))
		}
	}
	requireShares := func(what string) {
		t.Helper()
		scope := telemetry.Scope{Project: readsProject, Visible: []string{readsProject}}
		stats, err := reader.StageStats(t.Context(), scope, readsSince, readsUntil)
		if err != nil {
			t.Fatal(err)
		}
		summaries, err := reader.TypeSummaries(t.Context(), scope, readsSince, readsUntil)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, row := range stats {
			if row.IssueType == "chore" {
				got = append(got, row.Segment+" "+exact(*row.Share))
			}
		}
		for _, row := range summaries {
			if row.IssueType == "chore" {
				got = append(got, "largest "+*row.LargestSegment+" "+exact(*row.LargestShare))
			}
		}
		if want := []string{"implementer 0.25", "tester 0.75", "largest stage tester 0.75"}; !slices.Equal(got, want) {
			t.Errorf("%s, DR-8's type has the shares %q, want %q", what, got, want)
		}
	}

	requireFigures("events.issue_stage_figures", want)
	requireShares("with the union")
	if got, count := figures(hiddenProject, readsProject); count != 0 {
		t.Errorf("a viewer who sees DR alone reads DH's stage minutes: %v", got)
	}
	const public = "SELECT issue_key, minutes, repeat_minutes FROM events.issue_stage_figures_public WHERE issue_key IN ('DR-3', 'DH-2')"
	if got := store.Query(t, telemetrytest.Reader, public); got != "DR-3\t25\t15" {
		t.Errorf("legion_reader reads %q of DR-3 and the private DH-2, want DR-3's 25 and 15 minutes alone", got)
	}

	const view = "CREATE OR REPLACE VIEW events.issue_stage_figures\n"
	for _, made := range []struct {
		file, what string
		want       map[stageKey]stageRow
	}{
		{"20261222150030_dispatch_reads.up.sql", "control: the view that adds up the visits' lengths", added},
		{"20270102070000_stage_figures_union.up.sql", "the view made again", want},
	} {
		if err := store.Client(telemetrytest.Schema).Exec(t.Context(), migrationStatement(t, made.file, view)); err != nil {
			t.Fatalf("%s: %v", made.what, err)
		}
		requireFigures(made.what, made.want)
		requireShares(made.what)
	}
}

func TestTheReadersStatementsKeepTheViewersProjects(t *testing.T) {
	t.Parallel()
	var (
		mu         sync.Mutex
		statements []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		statements = append(statements, string(body))
		mu.Unlock()
		if strings.Contains(string(body), "FROM events.issue_stage_figures") {
			_, _ = io.WriteString(w, `{"project":"DR","issue_key":"DR-1","issue_type":"bug","stage":"tester","visits":2,"open_visits":1,"minutes":30,`+
				`"send_backs":1,"repeat_visits":1,"repeat_minutes":0,"open_since":"2026-12-15 10:45:00.000","computed_at":"2026-12-15 11:00:00.250"}`+"\n"+
				`{"project":"DR","issue_key":"DR-1","issue_type":"bug","stage":"architect","visits":1,"open_visits":0,"minutes":30,`+
				`"send_backs":0,"repeat_visits":0,"repeat_minutes":0,"open_since":null,"computed_at":"2026-12-15 11:00:00.250"}`+"\n")
		}
	}))
	t.Cleanup(server.Close)
	if reader := telemetry.NewReader(telemetry.Config{URL: server.URL, Schema: telemetrytest.Schema}); reader != nil {
		t.Error("a deployment with no read login has a reader")
	}
	reader := telemetry.NewReader(telemetry.Config{URL: server.URL, Read: telemetrytest.DispatchReader})
	ctx := t.Context()
	scope := telemetry.Scope{Project: readsProject, Visible: []string{readsProject, hiddenProject}}

	stages, err := reader.IssueStages(ctx, scope, []string{"DR-1", "DR-2"})
	if err != nil {
		t.Fatal(err)
	}
	want := []telemetry.IssueStage{
		{Project: "DR", IssueKey: "DR-1", IssueType: "bug", Stage: "tester", Visits: 2, OpenVisits: 1, Minutes: new(30.0), SendBacks: 1, RepeatVisits: 1,
			RepeatMinutes: new(0.0), OpenSince: new(time.Date(2026, 12, 15, 10, 45, 0, 0, time.UTC)), ComputedAt: new(time.Date(2026, 12, 15, 11, 0, 0, 250e6, time.UTC))},
		{Project: "DR", IssueKey: "DR-1", IssueType: "bug", Stage: "architect", Visits: 1, Minutes: new(30.0), RepeatMinutes: new(0.0),
			ComputedAt: new(time.Date(2026, 12, 15, 11, 0, 0, 250e6, time.UTC))},
	}
	// The api serves the rows as they are, so their JSON is what Dispatch shows.
	got, err := json.Marshal(stages)
	if err != nil {
		t.Fatal(err)
	}
	if wanted, _ := json.Marshal(want); string(got) != string(wanted) {
		t.Errorf("the reader decodes events.issue_stage_figures' rows as\n%s\nwant\n%s", got, wanted)
	}
	if _, err := reader.IssueSegments(ctx, scope, []string{"DR-1", "DR-10"}); err != nil {
		t.Fatal(err)
	}
	since, until := readsSince, readsUntil.In(time.FixedZone("UTC+2", 2*3600))
	if _, err := reader.StageStats(ctx, scope, since, until); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.TypeSummaries(ctx, scope, since, until); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.CIRuns(ctx, scope, since, until); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.CIJobs(ctx, scope, since, until); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.LeadTimes(ctx, scope, since, until); err != nil {
		t.Fatal(err)
	}
	const (
		viewer = "project = 'DR' AND has(CAST(['DR', 'DH'] AS Array(String)), project)"
		window = "since = '2026-12-14 00:00:00.000', until = '2026-12-21 00:00:00.000')"
	)
	reads := []string{
		"FROM events.issue_stage_figures\nWHERE " + viewer + " AND issue_key IN ('DR-1', 'DR-2')\n",
		"FROM events.issue_segment_figures\nWHERE " + viewer + " AND issue_key IN ('DR-1', 'DR-10')\n",
		"FROM events.stage_stats(issues = 'DR-%', " + window + "\nWHERE " + viewer + "\n",
		"FROM events.issue_type_summaries(issues = 'DR-%', " + window + "\nWHERE " + viewer + "\n",
		"FROM events.project_ci_runs(project = 'DR', " + window + "\nWHERE " + viewer + "\n",
		"FROM events.project_ci_jobs(project = 'DR', " + window + "\nWHERE " + viewer + "\n",
		"FROM events.project_lead_times(project = 'DR', " + window + "\nWHERE " + viewer + "\n",
	}
	mu.Lock()
	sent := slices.Clone(statements)
	mu.Unlock()
	if len(sent) != len(reads) {
		t.Fatalf("the reader sent %d statements, want %d:\n%s", len(sent), len(reads), strings.Join(sent, "\n\n"))
	}
	for i, read := range reads {
		if !strings.Contains(sent[i], read) || !strings.HasSuffix(sent[i], "\nFORMAT JSONEachRow") {
			t.Errorf("the reader's statement %d is\n%s\nwant one holding\n%s\nand asking for JSONEachRow", i+1, sent[i], read)
		}
	}

	for _, refused := range []struct {
		what string
		read func() error
	}{
		{"a project that is no project key", func() error {
			_, err := reader.CIRuns(ctx, telemetry.Scope{Project: "D'R", Visible: []string{"D'R"}}, since, until)
			return err
		}},
		{"a visible project that is no project key", func() error {
			_, err := reader.StageStats(ctx, telemetry.Scope{Project: readsProject, Visible: []string{readsProject, "DH') OR 1 = 1 OR ('"}}, since, until)
			return err
		}},
		{"an issue of another project", func() error {
			_, err := reader.IssueSegments(ctx, scope, []string{"DR-1", "DH-1"})
			return err
		}},
		{"an issue of another project in a stage read", func() error {
			_, err := reader.IssueStages(ctx, scope, []string{"DR-1", "DH-1"})
			return err
		}},
	} {
		if err := refused.read(); err == nil {
			t.Errorf("the reader reads a scope of %s", refused.what)
		}
	}
	for _, issue := range []string{"DR-0", "DR-00", "DR-007", "dr-1", "DR-1.5", "DR-1x", "DR-", "DR 7", "DR-1\n", "DR-1') OR ('1"} {
		if _, err := reader.IssueSegments(ctx, scope, []string{"DR-1", issue}); err == nil {
			t.Errorf("the reader reads segments of %q, which is no issue key", issue)
		}
		if _, err := reader.IssueStages(ctx, scope, []string{"DR-1", issue}); err == nil {
			t.Errorf("the reader reads stages of %q, which is no issue key", issue)
		}
	}
	if rows, err := reader.IssueSegments(ctx, scope, nil); rows != nil || err != nil {
		t.Errorf("the reader's read of no issue = %v, %v, want none", rows, err)
	}
	if rows, err := reader.IssueStages(ctx, scope, nil); rows != nil || err != nil {
		t.Errorf("the reader's stage read of no issue = %v, %v, want none", rows, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(statements) != len(reads) {
		t.Errorf("the refused reads and the reads of no issue sent %q, want no statement", statements[len(reads):])
	}
}
