package telemetry_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const ciDelayJobs = `INSERT INTO events.ci_jobs (repository, run_id, run_attempt, job_id, action, action_rank, status, delivery_id, received_at, written_at) VALUES
('acme/widgets', 9201, 1, 1, 'completed', 4, 'completed', 'j1', '2026-12-20 09:59:59', '2026-12-20 10:00:00'),
('acme/widgets', 9201, 1, 2, 'completed', 4, 'completed', 'j2', '2026-12-20 10:00:08', '2026-12-20 10:00:10'),
('acme/widgets', 9201, 1, 3, 'completed', 4, 'completed', 'j3', '2026-12-20 10:00:17', '2026-12-20 10:00:20'),
('acme/widgets', 9202, 1, 4, 'completed', 4, 'completed', 'j4', '2026-12-20 08:05:00', '2026-12-20 10:05:00'),
('acme/widgets', 9202, 1, 5, 'completed', 4, 'completed', 'j5', '2026-12-20 10:04:59', '2026-12-20 10:05:00'),
('acme/widgets', 9202, 1, 6, 'completed', 4, 'completed', 'j6', '2026-12-20 10:04:59', '2026-12-20 10:05:00'),
('acme/widgets', 9203, 1, 7, 'completed', 4, 'completed', 'j7', '2026-12-20 10:10:00.500', '2026-12-20 10:10:00'),
('acme/widgets', 9204, 1, 8, 'queued', 1, 'queued', 'j8', '2026-12-20 09:15:00', '2026-12-20 10:15:00'),
('acme/widgets', 9206, 1, 13, 'completed', 4, 'completed', 'j13', '2026-12-20 10:45:00', '2026-12-20 10:46:40'),
('acme/secret', 9301, 1, 9, 'completed', 4, 'completed', 'j9', '2026-12-20 04:30:00', '2026-12-20 10:30:00'),
('acme/secret', 9302, 1, 10, 'completed', 4, 'completed', 'j10', '2026-12-20 04:00:00', '2026-12-20 10:00:30')`

const ciDelayOthers = `INSERT INTO events.ci_runs (repository, run_id, run_attempt, action, action_rank, status, delivery_id, received_at, written_at) VALUES
('acme/widgets', 9201, 1, 'completed', 3, 'completed', 'r1', '2026-12-20 10:00:03', '2026-12-20 10:00:07'),
('acme/secret', 9301, 1, 'completed', 3, 'completed', 'r2', '2026-12-20 04:31:00', '2026-12-20 10:31:00');
INSERT INTO events.ci_markers (repository, delivery_id, event, object_id, action, received_at, written_at) VALUES
('acme/widgets', 'm1', 'workflow_job', 11, 'completed', '2026-12-20 10:04:55', '2026-12-20 10:05:00'),
('acme/secret', 'm2', 'workflow_job', 12, 'completed', '2026-12-20 04:32:00', '2026-12-20 10:32:00')`

func ciDelayStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	store := migratedStoreNoReader(t)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PUB", Visibility: model.ProjectPublic, EventID: 1, Repositories: []string{"acme/widgets"}},
		{Project: "PRIV", Visibility: model.ProjectPrivate, EventID: 2, Repositories: []string{"acme/secret"}},
	}); err != nil {
		t.Fatalf("store the snapshot of PUB and PRIV: %v", err)
	}
	return store
}

func seedCIDelay(t *testing.T, store *telemetrytest.Store, script string) {
	t.Helper()
	statements, err := telemetry.Statements(script)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range statements {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed: %v\n%s", err, statement)
		}
	}
}

// events.ci_write_delay shows how late the CI lane's rows were written after their latest receipt,
// apart from when they were written (REFERENCE.md, "events.ci_write_delay"). A message two hours
// late keeps its minute's largest delay beside two on time, and a later message on time leaves it
// there; a quiet minute has no row, and no column compares a time with now; a receipt later than
// its write, of two clocks, reads as less than 0. For each minute its rows add up to what
// events.bus_freshness counts, with the same newest write. The median is exact in a minute of
// 20,000 rows too, more than a sampled quantile keeps. A merge drops the row of an action a later
// one replaced, with its delay, and the first write of a message the bus delivered again, whose
// later write then gives its delay. Job 13's and run 9205's deliveries are each received twice,
// five minutes and an hour apart, past the stream's duplicate window of 2 minutes: the row the
// merge keeps has the second receipt, so the view gives the delay from it under a name that says
// latest receipt, and no column of the view is named a first arrival.
func TestTheCILanesWriteDelayShowsLateRowsApartFromFreshWrites(t *testing.T) {
	store := ciDelayStore(t)
	ctx := t.Context()
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(ctx, "SYSTEM STOP MERGES events.ci_jobs"); err != nil {
		t.Fatal(err)
	}
	seedCIDelay(t, store, ciDelayJobs+";\n"+ciDelayOthers)
	check := func(what, got string, want ...string) {
		t.Helper()
		if got != strings.Join(want, "\n") {
			t.Errorf("%s gives\n%s\nwant\n%s", what, got, strings.Join(want, "\n"))
		}
	}
	const byMinute = "SELECT stream, lane, kind, formatDateTime(minute, '%H:%i') AS clock, row_count, formatDateTime(newest_written_at, '%T'), " +
		"formatDateTime(newest_latest_receipt_at, '%T'), formatDateTime(oldest_latest_receipt_at, '%T'), " +
		"p50_latest_receipt_delay_seconds, max_latest_receipt_delay_seconds " +
		"FROM events.ci_write_delay WHERE minute < '2026-12-21 00:00:00' ORDER BY minute, kind"
	first := []string{
		"ENVOY_CI_EVENTS\tci\tworkflow_job\t10:00\t3\t10:00:20\t10:00:17\t09:59:59\t2\t3",
		"ENVOY_CI_EVENTS\tci\tworkflow_run\t10:00\t1\t10:00:07\t10:00:03\t10:00:03\t4\t4",
		"ENVOY_CI_EVENTS\tci\tmarker\t10:05\t1\t10:05:00\t10:04:55\t10:04:55\t5\t5",
		"ENVOY_CI_EVENTS\tci\tworkflow_job\t10:05\t3\t10:05:00\t10:04:59\t08:05:00\t1\t7200",
		"ENVOY_CI_EVENTS\tci\tworkflow_job\t10:10\t1\t10:10:00\t10:10:00\t10:10:00\t-0.5\t-0.5",
	}
	const firstReceipt = "ENVOY_CI_EVENTS\tci\tworkflow_job\t10:46\t1\t10:46:40\t10:45:00\t10:45:00\t100\t100"
	const secondReceipt = "ENVOY_CI_EVENTS\tci\tworkflow_job\t10:50\t1\t10:50:02\t10:50:00\t10:50:00\t2\t2"
	for _, login := range []telemetry.Login{telemetrytest.Reader, telemetrytest.DispatchReader} {
		check("events.ci_write_delay before a merge", store.Query(t, login, byMinute),
			append(first[:len(first):len(first)], "ENVOY_CI_EVENTS\tci\tworkflow_job\t10:15\t1\t10:15:00\t09:15:00\t09:15:00\t3600\t3600", firstReceipt)...)
	}
	check("the columns of events.ci_write_delay, each time of a receipt named a latest one,", store.Query(t, telemetrytest.Admin,
		"SELECT name FROM system.columns WHERE database = 'events' AND table = 'ci_write_delay' ORDER BY position"),
		"stream", "lane", "kind", "minute", "row_count", "newest_written_at", "newest_latest_receipt_at", "oldest_latest_receipt_at",
		"p50_latest_receipt_delay_seconds", "max_latest_receipt_delay_seconds")

	const minutes = " WHERE lane = 'ci' GROUP BY minute ORDER BY minute"
	fresh := store.Query(t, telemetrytest.Reader, "SELECT minute, sum(row_count), max(newest_written_at) FROM events.bus_freshness"+minutes)
	check("events.ci_write_delay by minute", store.Query(t, telemetrytest.Reader, "SELECT minute, sum(row_count), max(newest_written_at) FROM events.ci_write_delay"+minutes),
		fresh)
	if rows := strings.Count(fresh, "\n") + 1; rows != 5 {
		t.Errorf("events.bus_freshness gives %d minutes of the CI lane, want the 5 with a public row:\n%s", rows, fresh)
	}

	window := referenceSQL(t, "SELECT kind, max(newest_written_at) AS newest_write, max(newest_latest_receipt_at) AS newest_latest_receipt,")[0]
	late := referenceSQL(t, "SELECT minute, kind, row_count, p50_latest_receipt_delay_seconds, max_latest_receipt_delay_seconds, oldest_latest_receipt_at")[0]
	at := strings.NewReplacer("now()", "toDateTime('2026-12-20 10:55:00', 'UTC')")
	check("REFERENCE.md's read of an hour whose later messages were less late", store.Query(t, telemetrytest.Reader,
		"SELECT kind, largest_delay_seconds FROM ("+at.Replace(window)+") ORDER BY kind"),
		"marker\t5", "workflow_job\t7200", "workflow_run\t4")
	check("REFERENCE.md's read of the minutes a message was late in", store.Query(t, telemetrytest.Reader,
		"SELECT formatDateTime(minute, '%H:%i'), kind, max_latest_receipt_delay_seconds FROM ("+at.Replace(late)+") ORDER BY minute"),
		"10:05\tworkflow_job\t7200", "10:15\tworkflow_job\t3600")

	seedCIDelay(t, store, `INSERT INTO events.ci_jobs (repository, run_id, run_attempt, job_id, action, action_rank, status, delivery_id, received_at, written_at) VALUES
('acme/widgets', 9204, 1, 8, 'completed', 4, 'completed', 'j8b', '2026-12-20 10:19:59', '2026-12-20 10:20:00'),
('acme/widgets', 9201, 1, 3, 'completed', 4, 'completed', 'j3', '2026-12-20 10:00:17', '2026-12-20 10:40:17'),
('acme/widgets', 9206, 1, 13, 'completed', 4, 'completed', 'j13', '2026-12-20 10:50:00', '2026-12-20 10:50:02')`)
	check("events.ci_write_delay of a delivery received again after five minutes, before a merge", store.Query(t, telemetrytest.Reader,
		"SELECT * FROM ("+byMinute+") WHERE clock >= '10:46'"), firstReceipt, secondReceipt)
	if err := admin.Exec(ctx, "SYSTEM START MERGES events.ci_jobs"); err != nil {
		t.Fatal(err)
	}
	if err := admin.Exec(ctx, "OPTIMIZE TABLE events.ci_jobs FINAL"); err != nil {
		t.Fatal(err)
	}
	merged := append([]string{"ENVOY_CI_EVENTS\tci\tworkflow_job\t10:00\t2\t10:00:10\t10:00:08\t09:59:59\t1.5\t2"}, first[1:]...)
	check("events.ci_write_delay after a merge dropped the queued row of 10:15, the first write of job 3 and the first receipt of job 13", store.Query(t, telemetrytest.Reader, byMinute),
		append(merged, "ENVOY_CI_EVENTS\tci\tworkflow_job\t10:20\t1\t10:20:00\t10:19:59\t10:19:59\t1\t1",
			"ENVOY_CI_EVENTS\tci\tworkflow_job\t10:40\t1\t10:40:17\t10:00:17\t10:00:17\t2400\t2400", secondReceipt)...)

	seedCIDelay(t, store, "INSERT INTO events.ci_markers (repository, delivery_id, event, object_id, action, received_at, written_at) "+
		"SELECT 'acme/widgets', concat('median-', toString(number)), 'workflow_job', number + 100, 'completed', "+
		"written_at - toIntervalMillisecond(number), toDateTime64('2026-12-22 12:00:00', 3, 'UTC') AS written_at FROM numbers(20000)")
	check("events.ci_write_delay of a minute of 20,000 rows, whose exact median is between 9,999 and 10,000 ms,", store.Query(t, telemetrytest.Reader,
		"SELECT row_count, p50_latest_receipt_delay_seconds, max_latest_receipt_delay_seconds FROM events.ci_write_delay WHERE minute = '2026-12-22 12:00:00'"),
		"20000\t9.9995\t19.999")

	late9205 := func(received time.Time) float64 {
		t.Helper()
		insertBusRows(t, store, ciRowsReceived(t, received, ciState{run: 9205, attempt: 1, workflow: "late", action: "completed", conclusion: "success", delivery: 9205}.publish(t, received.UTC())))
		if err := admin.Exec(ctx, "OPTIMIZE TABLE events.ci_runs FINAL"); err != nil {
			t.Fatal(err)
		}
		answer := store.Query(t, telemetrytest.Reader, "SELECT max(max_latest_receipt_delay_seconds) FROM events.ci_write_delay WHERE kind = 'workflow_run' AND minute > now() - INTERVAL 1 HOUR")
		delay, err := strconv.ParseFloat(answer, 64)
		if err != nil {
			t.Fatalf("events.ci_write_delay gives a delay of %q: %v", answer, err)
		}
		return delay
	}
	now := time.Now()
	if delay := late9205(now.Add(-2 * time.Hour)); delay < 7200 {
		t.Errorf("events.ci_write_delay gives %v seconds for a run received two hours ago and written now, want at least 7200", delay)
	}
	if delay := late9205(now.Add(-time.Hour)); delay < 3600 || delay >= 7200 {
		t.Errorf("events.ci_write_delay gives %v seconds once that delivery was received again an hour ago, want the time from that latest receipt, at least 3600 and less than 7200", delay)
	}
}

// events.ci_write_delay runs no condition of a reader on a row of a private project's repository,
// and shows no minute that only such rows were written in. Controls: made again with its rule in
// WHERE, the same read meets such a row; and with no rule it shows the private minutes.
func TestTheCILanesWriteDelayReadsNoPrivateRepository(t *testing.T) {
	store := ciDelayStore(t)
	for _, table := range []struct{ name, columns, values string }{
		{"ci_jobs", "run_id, run_attempt, job_id, action, action_rank", "number, 1, number + 1, 'completed', 4"},
		{"ci_runs", "run_id, run_attempt, action, action_rank", "number + 1, 1, 'completed', 3"},
		{"ci_markers", "delivery_id, event, object_id, action", "toString(number), 'workflow_job', number + 1, 'completed'"},
	} {
		seedCIDelay(t, store, fmt.Sprintf("INSERT INTO events.%s (repository, received_at, written_at, %s) "+
			"SELECT if(number %% 10 = 0, 'acme/secret', 'acme/widgets'), written_at - INTERVAL 1 SECOND, "+
			"if(number %% 10 = 0, toDateTime64('2026-12-20 03:00:00', 3, 'UTC'), toDateTime64('2026-12-20 12:00:00', 3, 'UTC')) AS written_at, %s FROM numbers(3000)%s",
			table.name, table.columns, table.values, oneInsertedPart))
	}
	const private = "minute = toDateTime('2026-12-20 03:00:00', 'UTC')"
	query := "SELECT sum(row_count) FROM events.ci_write_delay WHERE throwIf(" + private + ") = 0"
	met := func() bool {
		t.Helper()
		answer, err := store.Client(telemetrytest.Reader).Query(t.Context(), query)
		switch {
		case telemetry.IsCode(err, throwIfNonZero):
			return true
		case err != nil:
			t.Fatalf("%s: %v", query, err)
		case strings.TrimSpace(answer) != "8100":
			t.Errorf("%s answers %q, want the 8100 public rows", query, answer)
		}
		return false
	}
	shown := "SELECT count() FROM events.ci_write_delay WHERE " + private
	if met() {
		t.Errorf("a read met a private repository's row: %s", query)
	}
	if got := store.Query(t, telemetrytest.Reader, shown); got != "0" {
		t.Errorf("events.ci_write_delay shows %s rows of the minute in which only a private repository's rows were written, want 0", got)
	}
	restore := changedView(t, store, "ci_write_delay", "WITH rowNumberInAllBlocks() AS apart\n", "", "PREWHERE ", "WHERE ")
	if !met() {
		t.Error("control: with its rule in WHERE, the read of events.ci_write_delay meets no private repository's row, so it cannot fail")
	}
	restore()
	restore = changedView(t, store, "ci_write_delay", "repository NOT IN (SELECT repository FROM events.private_repositories)", "1")
	if got := store.Query(t, telemetrytest.Reader, shown); got != "3" {
		t.Errorf("control: with no private rule, events.ci_write_delay shows %s rows of the private minute, want 3, one for each kind", got)
	}
	restore()
}
