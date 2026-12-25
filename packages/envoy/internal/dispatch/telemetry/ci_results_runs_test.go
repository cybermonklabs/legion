package telemetry_test

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// TestCIResultsRunsReadsAttemptsMarkersAndTheCIStreamsNewestWrite reads, as legion_dispatch_reader,
// the CI-results runs of acme/app and acme/lib from a store whose rows a test inserts by hand, at
// times relative to now. It wants each attempt of a CI-results workflow's run whose updated_at
// (else run_started_at) is at or after since, at its newest action (FINAL), with its jobs counted:
// a run requested then completed is one completed row; a re-run gives a row for each attempt, the
// second in progress with both its jobs completed; a run with one job still in progress counts one
// of two; a completed run that holds no updated_at is kept by its start. It wants no row of a run
// older than since, of another workflow, or of a repository not asked for. It wants a completed
// workflow_run marker whose delivery events.github_deliveries holds read as a completed run from
// that delivery's payload, a completed marker of acme/lib with no delivery as Unresolved, and
// neither a marker that is not a completion nor one received before since. It wants
// NewestWrittenAt zero while the CI stream's only write in events.bus is two days old (a newer
// write of another stream counts nothing), and the time of a CI-stream write ten minutes old once
// one is written.
func TestCIResultsRunsReadsAttemptsMarkersAndTheCIStreamsNewestWrite(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.MigrateSchema(t)
	store.GrantReaders(t)
	admin := store.Client(telemetrytest.Admin)
	exec := func(statement string) {
		t.Helper()
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	at := func(d time.Duration) string { return "'" + ago(d).Format("2006-01-02 15:04:05.000") + "'" }
	since := ago(6 * 24 * time.Hour)
	push, scheduled := contracts.CIResultsPushPath, contracts.CIResultsPath

	run := func(repo string, id, attempt int, action string, rank int, path, event, branch, started, updated string) string {
		return fmt.Sprintf("('%s', %d, %d, '%s', %d, '%s', '%s', '%s', %s, %s, now64(3), now64(3))", repo, id, attempt, action, rank, path, event, branch, started, updated)
	}
	exec("INSERT INTO events.ci_runs (repository, run_id, run_attempt, action, action_rank, path, event, head_branch, run_started_at, updated_at, received_at, written_at) VALUES " + strings.Join([]string{
		run("acme/app", 5, 1, "completed", 3, push, "push", "main", at(3*time.Hour), at(2*time.Hour)),
		run("acme/app", 10, 1, "requested", 1, push, "push", "feature", at(3*time.Hour), at(3*time.Hour)),
		run("acme/app", 10, 1, "completed", 3, push, "push", "feature", at(3*time.Hour), at(2*time.Hour)),
		run("acme/app", 11, 1, "completed", 3, push, "push", "main", at(6*time.Hour), at(5*time.Hour)),
		run("acme/app", 11, 2, "in_progress", 2, push, "push", "main", at(2*time.Hour), at(90*time.Minute)),
		run("acme/app", 12, 1, "completed", 3, scheduled, "schedule", "main", at(8*24*time.Hour), at(8*24*time.Hour)),
		run("acme/app", 13, 1, "completed", 3, ".github/workflows/ci.yaml", "push", "main", at(time.Hour), at(30*time.Minute)),
		run("acme/app", 15, 1, "in_progress", 2, scheduled, "schedule", "main", at(50*time.Minute), at(50*time.Minute)),
		run("acme/app", 18, 1, "completed", 3, scheduled, "schedule", "main", at(4*time.Hour), "NULL"),
		run("other/repo", 14, 1, "completed", 3, push, "push", "main", at(3*time.Hour), at(2*time.Hour)),
	}, ", "))
	job := func(id, attempt, jobID int, action string, rank int, completed string) string {
		return fmt.Sprintf("('acme/app', %d, %d, %d, '%s', %d, %s, now64(3), now64(3))", id, attempt, jobID, action, rank, completed)
	}
	exec("INSERT INTO events.ci_jobs (repository, run_id, run_attempt, job_id, action, action_rank, completed_at, received_at, written_at) VALUES " + strings.Join([]string{
		job(10, 1, 101, "in_progress", 3, "NULL"),
		job(10, 1, 101, "completed", 4, at(125*time.Minute)),
		job(11, 1, 111, "completed", 4, at(310*time.Minute)),
		job(11, 2, 112, "completed", 4, at(80*time.Minute)),
		job(11, 2, 113, "completed", 4, at(70*time.Minute)),
		job(15, 1, 151, "completed", 4, at(40*time.Minute)),
		job(15, 1, 152, "in_progress", 3, "NULL"),
	}, ", "))
	marker := func(repo, delivery string, id int, action, received string) string {
		return fmt.Sprintf("('%s', '%s', 'workflow_run', %d, '%s', 'body too large', %s, '', now64(3))", repo, delivery, id, action, received)
	}
	exec("INSERT INTO events.ci_markers (repository, delivery_id, event, object_id, action, reason, received_at, project_key, written_at) VALUES " + strings.Join([]string{
		marker("acme/app", "d-resolved", 16, "completed", at(time.Hour)),
		marker("acme/app", "d-progress", 19, "in_progress", at(time.Hour)),
		marker("acme/app", "d-old", 20, "completed", at(8*24*time.Hour)),
		marker("acme/lib", "d-unresolved", 17, "completed", at(2*time.Hour)),
		marker("other/repo", "d-other", 21, "completed", at(time.Hour)),
	}, ", "))
	rfc := func(d time.Duration) string { return ago(d).Format(time.RFC3339) }
	delivery := func(id, action, payload string) string {
		return fmt.Sprintf("('github.%s', '%s', '', 'acme/app', 'workflow', '%s', 0, now64(3), '%s', '', '', now64(3))", id, id, action, payload)
	}
	exec("INSERT INTO events.github_deliveries (fact_key, delivery_id, event_id, repository, kind, action, number, received_at, payload, subject, project_key, written_at) VALUES " + strings.Join([]string{
		delivery("d-resolved", "completed", fmt.Sprintf(`{"kind":"workflow","action":"completed","repo":"acme/app","path":%q,"event":"schedule","head_branch":"main","run_id":"16","run_attempt":"1","run_started_at":%q,"updated_at":%q}`,
			scheduled, rfc(210*time.Minute), rfc(time.Hour))),
		delivery("d-progress", "in_progress", fmt.Sprintf(`{"kind":"workflow","action":"in_progress","repo":"acme/app","path":%q,"event":"schedule","head_branch":"main","run_id":"19","run_attempt":"1"}`, scheduled)),
	}, ", "))
	exec("INSERT INTO events.bus (stream, subject, written_at, body) VALUES " +
		"('ENVOY_CI_EVENTS', 'notifications.ci.test.freshness', " + at(50*time.Hour) + ", '{}'), " +
		"('ENVOY_NOTIFICATIONS', 'notifications.test.freshness', " + at(time.Minute) + ", '{}')")

	reader := telemetry.NewReader(telemetry.Config{URL: store.URL, Read: telemetrytest.DispatchReader})
	answer, err := reader.CIResultsRuns(t.Context(), []string{"acme/app", "acme/lib"}, since, 9)
	if err != nil {
		t.Fatalf("read the CI-results runs as legion_dispatch_reader: %v", err)
	}
	want := []telemetry.CIResultsRun{
		{Repository: "acme/app", RunID: 10, Attempt: 1, Path: push, Event: "push", HeadBranch: "feature", Completed: true,
			RunStartedAt: ago(3 * time.Hour), UpdatedAt: ago(2 * time.Hour), Jobs: 1, JobsCompleted: 1, JobsCompletedAt: ago(125 * time.Minute)},
		{Repository: "acme/app", RunID: 11, Attempt: 1, Path: push, Event: "push", HeadBranch: "main", Completed: true,
			RunStartedAt: ago(6 * time.Hour), UpdatedAt: ago(5 * time.Hour), Jobs: 1, JobsCompleted: 1, JobsCompletedAt: ago(310 * time.Minute)},
		{Repository: "acme/app", RunID: 11, Attempt: 2, Path: push, Event: "push", HeadBranch: "main",
			RunStartedAt: ago(2 * time.Hour), UpdatedAt: ago(90 * time.Minute), Jobs: 2, JobsCompleted: 2, JobsCompletedAt: ago(70 * time.Minute)},
		{Repository: "acme/app", RunID: 15, Attempt: 1, Path: scheduled, Event: "schedule", HeadBranch: "main",
			RunStartedAt: ago(50 * time.Minute), UpdatedAt: ago(50 * time.Minute), Jobs: 2, JobsCompleted: 1, JobsCompletedAt: ago(40 * time.Minute)},
		{Repository: "acme/app", RunID: 18, Attempt: 1, Path: scheduled, Event: "schedule", HeadBranch: "main", Completed: true,
			RunStartedAt: ago(4 * time.Hour)},
		{Repository: "acme/app", RunID: 16, Attempt: 1, Path: scheduled, Event: "schedule", HeadBranch: "main", Completed: true,
			RunStartedAt: ago(210 * time.Minute), UpdatedAt: ago(time.Hour)},
	}
	if len(answer.Runs) != len(want) {
		t.Fatalf("CIResultsRuns gave %d runs, want %d:\n got %+v\nwant %+v", len(answer.Runs), len(want), answer.Runs, want)
	}
	for i := range want {
		if got := answer.Runs[i]; !sameStoredRun(got, want[i]) {
			t.Errorf("run %d = %+v, want %+v", i, got, want[i])
		}
	}
	if !reflect.DeepEqual(answer.Unresolved, []string{"acme/lib"}) {
		t.Errorf("Unresolved = %q, want [acme/lib]: the completed marker with no delivery, and not acme/app's marker received before since", answer.Unresolved)
	}
	if !answer.NewestWrittenAt.IsZero() {
		t.Errorf("NewestWrittenAt = %s while the CI stream's only write is 50 hours old, want the zero time", answer.NewestWrittenAt)
	}

	exec("INSERT INTO events.bus (stream, subject, written_at, body) VALUES ('ENVOY_CI_EVENTS', 'notifications.ci.test.freshness', " + at(10*time.Minute) + ", '{}')")
	answer, err = reader.CIResultsRuns(t.Context(), []string{"acme/app", "acme/lib"}, since, 9)
	if err != nil {
		t.Fatalf("read the CI-results runs again: %v", err)
	}
	if !answer.NewestWrittenAt.Equal(ago(10 * time.Minute)) {
		t.Errorf("NewestWrittenAt = %s, want %s, the CI stream's write ten minutes ago", answer.NewestWrittenAt, ago(10*time.Minute))
	}
}

func sameStoredRun(got, want telemetry.CIResultsRun) bool {
	times := [][2]time.Time{{got.RunStartedAt, want.RunStartedAt}, {got.UpdatedAt, want.UpdatedAt}, {got.JobsCompletedAt, want.JobsCompletedAt}}
	for _, pair := range times {
		if !pair[0].Equal(pair[1]) {
			return false
		}
	}
	got.RunStartedAt, got.UpdatedAt, got.JobsCompletedAt = want.RunStartedAt, want.UpdatedAt, want.JobsCompletedAt
	return got == want
}

// TestCIResultsRunsReadsNoRowOfTheHistoryBelowItsRunBound loads acme/app's history of other
// workflows below a run id bound, 100,000 attempts, and five CI-results attempts above it, and
// reads the CI-results runs with that bound, as legion_dispatch_reader. It then loads 400,000 more
// attempts below the bound and reads again. It wants both reads to give the five attempts, and the
// second read of events.ci_runs (system.query_log's read_rows) to read no more than two granules
// (16,384 rows) more than the first, so the read does not grow with the store's history. Control:
// the same read with no bound reads every one of the 500,005 rows, so the measure sees a read that
// does grow.
func TestCIResultsRunsReadsNoRowOfTheHistoryBelowItsRunBound(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	store.MigrateSchema(t)
	store.GrantReaders(t)
	admin := store.Client(telemetrytest.Admin)
	exec := func(statement string) {
		t.Helper()
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const bound = 10_000_000
	history := func(first, count int) {
		t.Helper()
		exec(fmt.Sprintf("INSERT INTO events.ci_runs (repository, run_id, run_attempt, action, action_rank, path, event, head_branch, run_started_at, updated_at, received_at, written_at) "+
			"SELECT 'acme/app', %d + number, 1, 'completed', 3, '.github/workflows/ci.yaml', 'push', 'main', now64(3) - INTERVAL 1 HOUR, now64(3) - INTERVAL 1 HOUR, now64(3), now64(3) FROM numbers(%d)", first, count))
	}
	history(1, 100_000)
	exec("INSERT INTO events.ci_runs (repository, run_id, run_attempt, action, action_rank, path, event, head_branch, run_started_at, updated_at, received_at, written_at) " +
		fmt.Sprintf("SELECT 'acme/app', %d + number, 1, 'completed', 3, %s, 'push', 'main', now64(3) - INTERVAL 2 HOUR, now64(3) - INTERVAL 1 HOUR, now64(3), now64(3) FROM numbers(5)",
			bound+1, "'"+contracts.CIResultsPushPath+"'"))
	exec("OPTIMIZE TABLE events.ci_runs FINAL")
	reader := telemetry.NewReader(telemetry.Config{URL: store.URL, Read: telemetrytest.DispatchReader})
	since := time.Now().UTC().Add(-6 * 24 * time.Hour)
	readRows := func(after int64) uint64 {
		t.Helper()
		answer, err := reader.CIResultsRuns(t.Context(), []string{"acme/app"}, since, after)
		if err != nil {
			t.Fatalf("read the CI-results runs after run %d: %v", after, err)
		}
		if len(answer.Runs) != 5 {
			t.Fatalf("the read after run %d gave %d attempts, want the 5 CI-results attempts", after, len(answer.Runs))
		}
		exec("SYSTEM FLUSH LOGS")
		got := store.Query(t, telemetrytest.Admin, "SELECT read_rows FROM system.query_log WHERE type = 'QueryFinish' AND user = '"+telemetrytest.DispatchReader.User+
			"' AND query LIKE '%FROM events.ci_runs FINAL%' AND query LIKE '%run_id > "+strconv.FormatInt(after, 10)+" %' ORDER BY event_time_microseconds DESC LIMIT 1")
		rows, err := strconv.ParseUint(strings.TrimSpace(got), 10, 64)
		if err != nil {
			t.Fatalf("UNKNOWN: system.query_log holds no finished read of events.ci_runs after run %d (%q): %v", after, got, err)
		}
		return rows
	}
	first := readRows(bound)
	history(100_001, 400_000)
	exec("OPTIMIZE TABLE events.ci_runs FINAL")
	second := readRows(bound)
	if second > first+16_384 {
		t.Errorf("the bounded read read %d rows of events.ci_runs after 400,000 attempts below its bound were added, %d before: it grows with the store's history", second, first)
	}
	if unbounded := readRows(0); unbounded < 500_005 {
		t.Errorf("control: the read with no bound read %d rows, want all 500,005, so the measure can see a read that grows", unbounded)
	}
	t.Logf("events.ci_runs rows read: %d with 100,000 rows below the bound, %d with 500,000", first, second)
}
