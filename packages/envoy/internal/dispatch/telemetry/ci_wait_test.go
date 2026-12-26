package telemetry_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestIssueCIWaits(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	runStoreCases(t, store,
		storeCase{"TestIssueCIWaitsIncludeEveryHeadAndUnionOverlaps", issueCIWaitsIncludeEveryHeadAndUnionOverlaps},
		storeCase{"TestIssueCIWaitsKeepMissingQueueTimeUnknown", issueCIWaitsKeepMissingQueueTimeUnknown},
		storeCase{"TestIssueCIWaitPublicTotalHidesPrivateJobs", issueCIWaitPublicTotalHidesPrivateJobs},
	)
}

func TestIssueCIWaitUnknownAttemptDoesNotInventJoblessTime(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	issueCIWaitUnknownAttemptDoesNotInventJoblessTime(t, store)
}

func TestIssueCIWaitIntervals(t *testing.T) {
	setupStarted := time.Now()
	store := migratedStore(t)
	t.Logf("setting up the migrated store and reader took %s", time.Since(setupStarted))
	holdTimelineRefreshes(t, store)
	runStoreCases(t, store,
		storeCase{"TestIssueCIWaitUnsplitOverlap", issueCIWaitUnsplitOverlap},
		storeCase{"TestIssueCIWaitClassifiesOpenParentAttempt", issueCIWaitClassifiesOpenParentAttempt},
		storeCase{"TestIssueCIWaitClassifiesNonRunningAndInvalid", issueCIWaitClassifiesNonRunningAndInvalid},
		storeCase{"TestIssueCIWaitTracksQueuedStatus", issueCIWaitTracksQueuedStatus},
	)
}

func TestIssueCIWaitReceipts(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	runStoreCases(t, store,
		storeCase{"TestIssueCIWaitUnionsManyJobs", issueCIWaitUnionsManyJobs},
		storeCase{"TestIssueCIWaitReconcilesRunAttemptByStart", issueCIWaitReconcilesRunAttemptByStart},
		storeCase{"TestIssueCIWaitUnknownParentAttemptStaysUnknown", issueCIWaitUnknownParentAttemptStaysUnknown},
	)
}

type storeCase struct {
	name string
	run  func(*testing.T, *telemetrytest.Store)
}

func runStoreCases(t *testing.T, store *telemetrytest.Store, cases ...storeCase) {
	t.Helper()
	reset := false
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if reset {
				resetEventRows(t, store)
			}
			reset = true
			test.run(t, store)
		})
	}
}

func resetEventRows(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	store.Settle(t)
	const tables = `SELECT DISTINCT table FROM system.parts
WHERE active AND database = 'events' AND table != 'legion_schema_versions'`
	admin := store.Client(telemetrytest.Admin)
	for table := range strings.FieldsSeq(store.Query(t, telemetrytest.Admin, tables)) {
		if err := admin.Exec(t.Context(), "TRUNCATE TABLE events."+table+" SYNC"); err != nil {
			t.Fatalf("reset events.%s: %v", table, err)
		}
	}
}

// Two pull requests have overlapping jobs, and one has a rerun with no job.
// The issue has 4 queue minutes, 20 execution minutes, and 2 unsplit minutes.
// An uncredited head must not contribute, nor may another issue's pull request. The same pull
// request credited in another project keeps its heads there. A latest-head-only join loses work.
func issueCIWaitsIncludeEveryHeadAndUnionOverlaps(t *testing.T, store *telemetrytest.Store) {
	f := newTimelineFixture(t)
	f.issue("TL-91", "issue.created", "2026-12-10T09:00:00Z", "2026-12-10T09:00:00Z", "in_progress", []string{"type:proof"}, nil, "")
	f.dispatch("TL-91", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": "acme/widgets", "number": 91, "to": "TL-91"})
	f.dispatch("TL-91", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": "acme/widgets", "number": 92, "to": "TL-91"})
	f.issue("TL-92", "issue.created", "2026-12-10T09:00:00Z", "2026-12-10T09:00:00Z", "in_progress", []string{"type:proof"}, nil, "")
	f.dispatch("TL-92", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": "acme/widgets", "number": 93, "to": "TL-92"})
	const first = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const last = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	const unrelated = "cccccccccccccccccccccccccccccccccccccccc"
	const secondPull = "dddddddddddddddddddddddddddddddddddddddd"
	const otherIssue = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	for _, pr := range []struct{ action, at, sha string }{
		{"opened", "2026-12-10T09:00:00Z", first},
		{"synchronize", "2026-12-10T09:10:00Z", last},
	} {
		f.github("pull_request", pr.at, map[string]any{
			"action": pr.action, "number": 91,
			"pull_request": map[string]any{"number": 91, "state": "open", "head": map[string]any{"sha": pr.sha, "ref": "work"}},
			"repository":   map[string]any{"full_name": "acme/widgets"}, "sender": map[string]any{"login": "octo"},
		})
	}
	f.github("pull_request", "2026-12-10T09:00:00Z", map[string]any{
		"action": "opened", "number": 92,
		"pull_request": map[string]any{"number": 92, "state": "open", "head": map[string]any{"sha": secondPull, "ref": "other"}},
		"repository":   map[string]any{"full_name": "acme/widgets"}, "sender": map[string]any{"login": "octo"},
	})
	f.github("pull_request", "2026-12-10T09:00:00Z", map[string]any{
		"action": "opened", "number": 93,
		"pull_request": map[string]any{"number": 93, "state": "open", "head": map[string]any{"sha": otherIssue, "ref": "other-issue"}},
		"repository":   map[string]any{"full_name": "acme/widgets"}, "sender": map[string]any{"login": "octo"},
	})
	f.send(store)

	admin := store.Client(telemetrytest.Admin)
	const otherProject = `INSERT INTO events.pull_request_credit_events (project,event_id,issued_at,repo,number,to_issue,written_at)
VALUES ('ZZ',88000,'2026-12-10 09:00:00','acme/widgets',91,'ZZ-91','2026-12-10 09:00:00')`
	if err := admin.Exec(t.Context(), otherProject); err != nil {
		t.Fatal(err)
	}
	const insert = `INSERT INTO events.ci_jobs (repository,run_id,run_attempt,job_id,action,action_rank,status,conclusion,name,head_sha,created_at,started_at,completed_at,delivery_id,received_at,written_at) VALUES
('acme/widgets',1,1,101,'completed',4,'completed','success','one','%s','2026-12-10 09:01:00','2026-12-10 09:03:00','2026-12-10 09:10:00','j1','2026-12-10 09:10:00','2026-12-10 09:10:00'),
('acme/widgets',1,1,102,'completed',4,'completed','success','two','%s','2026-12-10 09:02:00','2026-12-10 09:04:00','2026-12-10 09:08:00','j2','2026-12-10 09:08:00','2026-12-10 09:08:00'),
('acme/widgets',2,1,201,'completed',4,'completed','success','three','%s','2026-12-10 09:10:00','2026-12-10 09:12:00','2026-12-10 09:20:00','j3','2026-12-10 09:20:00','2026-12-10 09:20:00'),
('acme/widgets',1,2,103,'completed',4,'completed','success','rerun','%s','2026-12-10 09:21:00','2026-12-10 09:22:00','2026-12-10 09:25:00','j4','2026-12-10 09:25:00','2026-12-10 09:25:00'),
('acme/widgets',3,1,301,'completed',4,'completed','success','unrelated','%s','2026-12-10 09:00:00','2026-12-10 09:01:00','2026-12-10 09:59:00','j5','2026-12-10 09:59:00','2026-12-10 09:59:00'),
('acme/widgets',6,1,601,'completed',4,'completed','success','other pull','%s','2026-12-10 09:00:00','2026-12-10 09:05:00','2026-12-10 09:15:00','j6','2026-12-10 09:15:00','2026-12-10 09:15:00'),
('acme/widgets',7,1,701,'completed',4,'completed','success','other issue','%s','2026-12-10 09:00:00','2026-12-10 09:02:00','2026-12-10 09:40:00','j7','2026-12-10 09:40:00','2026-12-10 09:40:00')`
	if err := admin.Exec(t.Context(), fmt.Sprintf(insert, first, first, last, first, unrelated, secondPull, otherIssue)); err != nil {
		t.Fatal(err)
	}
	if err := admin.Exec(t.Context(), "INSERT INTO events.ci_jobs SELECT * FROM events.ci_jobs WHERE repository = 'acme/widgets' AND job_id = 101"); err != nil {
		t.Fatal(err)
	}
	const runsInsert = `INSERT INTO events.ci_runs (repository,run_id,run_attempt,action,action_rank,status,conclusion,name,head_sha,created_at,run_started_at,updated_at,delivery_id,received_at,written_at) VALUES
('acme/widgets',1,1,'completed',3,'completed','success','first','%s','2026-12-10 09:01:00','2026-12-10 09:03:00','2026-12-10 09:10:00','r1','2026-12-10 09:10:00','2026-12-10 09:10:00'),
('acme/widgets',1,2,'completed',3,'completed','success','rerun','%s','2026-12-10 09:21:00','2026-12-10 09:22:00','2026-12-10 09:25:00','r2','2026-12-10 09:25:00','2026-12-10 09:25:00'),
('acme/widgets',2,1,'completed',3,'completed','success','second','%s','2026-12-10 09:10:00','2026-12-10 09:12:00','2026-12-10 09:20:00','r3','2026-12-10 09:20:00','2026-12-10 09:20:00'),
('acme/widgets',3,1,'completed',3,'completed','success','unrelated','%s','2026-12-10 09:00:00','2026-12-10 09:01:00','2026-12-10 09:59:00','r4','2026-12-10 09:59:00','2026-12-10 09:59:00'),
('acme/widgets',4,2,'completed',3,'completed','success','no jobs','%s','2026-12-10 09:00:00','2026-12-10 09:27:00','2026-12-10 09:29:00','r5','2026-12-10 09:29:00','2026-12-10 09:29:00')`
	if err := admin.Exec(t.Context(), fmt.Sprintf(runsInsert, first, first, last, unrelated, last)); err != nil {
		t.Fatal(err)
	}
	if err := admin.Exec(t.Context(), "INSERT INTO events.ci_runs SELECT * FROM events.ci_runs WHERE repository = 'acme/widgets' AND run_id = 1 AND run_attempt = 1"); err != nil {
		t.Fatal(err)
	}
	const query = "SELECT repo, number, job_count, run_only_count, observed_queue_seconds, observed_run_seconds, observed_unsplit_seconds, queue_missing_count, run_missing_count FROM events.issue_ci_waits(project = 'TL', issue_key = 'TL-91') WHERE number = 91"
	const want = "acme/widgets\t91\t4\t1\t300\t1080\t120\t1\t1"
	if got := timelineRows(t, store, query); got != want {
		t.Errorf("CI waits: got %q, want %q", got, want)
	}
	const jobs = "SELECT head_sha, run_id, run_attempt, job_id FROM events.issue_ci_jobs(project = 'TL', issue_key = 'TL-91') WHERE number = 91 ORDER BY job_id"
	wantJobs := strings.Join([]string{first + "\t1\t1\t101", first + "\t1\t1\t102", first + "\t1\t2\t103", last + "\t2\t1\t201"}, "\n")
	if got := timelineRows(t, store, jobs); got != wantJobs {
		t.Errorf("CI jobs: got %q, want %q", got, wantJobs)
	}
	const runs = "SELECT head_sha, run_id, run_attempt, conclusion FROM events.issue_ci_runs(project = 'TL', issue_key = 'TL-91') ORDER BY run_id, run_attempt"
	if got, want := timelineRows(t, store, runs), first+"\t1\t1\tsuccess\n"+first+"\t1\t2\tsuccess\n"+last+"\t2\t1\tsuccess\n"+last+"\t4\t2\tsuccess"; got != want {
		t.Errorf("CI runs: got %q, want %q", got, want)
	}
	const total = "SELECT job_count, run_only_count, observed_queue_seconds, observed_run_seconds, observed_unsplit_seconds, round(unsplit_share, 6), queue_missing_count, run_missing_count FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-91')"
	if got, want := timelineRows(t, store, total), "5\t1\t240\t1200\t120\t0.076923\t1\t1"; got != want {
		t.Errorf("issue CI total: got %q, want %q", got, want)
	}
	const otherPull = "SELECT job_count, observed_queue_seconds, observed_run_seconds FROM events.issue_ci_waits(project = 'TL', issue_key = 'TL-91') WHERE number = 92"
	if got, want := timelineRows(t, store, otherPull), "1\t300\t600"; got != want {
		t.Errorf("the second pull request's CI: got %q, want %q", got, want)
	}

	const heads = "SELECT head_sha, formatDateTime(from_at, '%H:%i'), ifNull(formatDateTime(to_at, '%H:%i'), 'open') FROM events.pull_request_heads(project = 'TL', issue_key = 'TL-91') WHERE number = 91 ORDER BY from_at"
	if got, want := timelineRows(t, store, heads), first+"\t09:00\t09:10\n"+last+"\t09:10\topen"; got != want {
		t.Errorf("head spans: got %q, want %q", got, want)
	}
	const otherProjectHeads = "SELECT project, issue_key, number, head_sha FROM events.pull_request_heads(project = 'ZZ', issue_key = 'ZZ-91') ORDER BY from_at"
	if got, want := timelineRows(t, store, otherProjectHeads), "ZZ\tZZ-91\t91\t"+first+"\nZZ\tZZ-91\t91\t"+last; got != want {
		t.Errorf("the same pull request credited in another project: got %q, want %q", got, want)
	}
	const scopes = "SELECT (SELECT count() FROM events.pull_request_heads(project = 'TL', issue_key = 'TL-92')), (SELECT count() FROM events.pull_request_heads(project = 'ZZ', issue_key = 'TL-91')), (SELECT count() FROM events.pull_request_heads(project = 'TL', issue_key = 'ZZ-91')), (SELECT count() FROM events.issue_ci_jobs(project = 'TL', issue_key = 'TL-92'))"
	if got, want := timelineRows(t, store, scopes), "1\t0\t0\t1"; got != want {
		t.Errorf("cross-project and cross-issue controls: got %q, want %q", got, want)
	}
	refreshCI(t, store)
	const public = "SELECT (SELECT count() FROM events.issue_ci_jobs_public(project = 'TL', issue_key = 'TL-91')), (SELECT count() FROM events.issue_ci_totals_public WHERE project = 'TL' AND issue_key = 'TL-91')"
	if got := store.Query(t, telemetrytest.Reader, public); got != "0\t0" {
		t.Errorf("without a visibility snapshot the reader sees %q, want neither jobs nor totals", got)
	}
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "TL", EventID: 90001, Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got := store.Query(t, telemetrytest.Reader, public); got != "5\t1" {
		t.Errorf("public control: the reader sees %q, want five jobs and one total", got)
	}
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "TL", EventID: 90002, Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}},
		{Project: "PV", EventID: 90002, Visibility: "private", Repositories: []string{"acme/widgets"}},
	}); err != nil {
		t.Fatal(err)
	}
	if got := store.Query(t, telemetrytest.Reader, public); got != "0\t0" {
		t.Errorf("a private repository exposes %q jobs and totals, want neither", got)
	}

	// Recreate the production heads view as the erroneous last-head-only join.
	changeCIHeadFilter(t, store, "head_sha = '"+last+"'")
	if got := timelineRows(t, store, query); got == want {
		t.Errorf("control: latest-head-only join still returned %q", got)
	} else {
		t.Logf("control: latest-head-only join returned %q, not %q", got, want)
	}
}

// changeCIHeadFilter mutates the production heads view for a control and
// restores it on cleanup.
func changeCIHeadFilter(t *testing.T, store *telemetrytest.Store, condition string) {
	t.Helper()
	original := timelineStatement(t, "CREATE OR REPLACE VIEW events.pull_request_heads_of\n")
	if !strings.Contains(original, "head_sha != ''") {
		t.Fatal("control cannot find the production head filter")
	}
	mutant := strings.Replace(original, "head_sha != ''", condition, 1)
	if err := store.Client(telemetrytest.Schema).Exec(t.Context(), mutant); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := store.Client(telemetrytest.Schema).Exec(ctx, original); err != nil {
			t.Errorf("restore heads view: %v", err)
		}
	})
}

// A review delivery recovers a head with no PR delivery. Missing job queue
// time and a jobless run's queue/execution split remain unknown.
func issueCIWaitsKeepMissingQueueTimeUnknown(t *testing.T, store *telemetrytest.Store) {
	f := newTimelineFixture(t)
	f.issue("TL-92", "issue.created", "2026-12-10T09:00:00Z", "2026-12-10T09:00:00Z", "in_progress", []string{"type:proof"}, nil, "")
	f.dispatch("TL-92", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": "acme/widgets", "number": 92, "to": "TL-92"})
	f.github("pull_request", "2026-12-10T09:00:00Z", map[string]any{
		"action": "reopened", "number": 92,
		"pull_request": map[string]any{"number": 92, "state": "open", "head": map[string]any{"sha": "dddddddddddddddddddddddddddddddddddddddd", "ref": "work"}},
		"repository":   map[string]any{"full_name": "acme/widgets"}, "sender": map[string]any{"login": "octo"},
	})
	f.github("pull_request_review", "2026-12-10T09:00:30Z", map[string]any{
		"action":       "submitted",
		"review":       map[string]any{"id": 9201, "state": "approved", "submitted_at": "2026-12-10T09:00:30Z"},
		"pull_request": map[string]any{"number": 92, "head": map[string]any{"sha": "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"}},
		"repository":   map[string]any{"full_name": "acme/widgets"}, "sender": map[string]any{"login": "octo"},
	})
	f.send(store)
	const job = `INSERT INTO events.ci_jobs (repository,run_id,run_attempt,job_id,action,action_rank,status,conclusion,name,head_sha,created_at,started_at,completed_at,delivery_id,received_at,written_at) VALUES
('acme/widgets',4,1,401,'completed',4,'completed','success','job','eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee',NULL,'2026-12-10 09:01:00','2026-12-10 09:08:00','job','2026-12-10 09:08:00','2026-12-10 09:08:00')`
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	const run = `INSERT INTO events.ci_runs (repository,run_id,run_attempt,action,action_rank,status,conclusion,name,head_sha,created_at,run_started_at,updated_at,delivery_id,received_at,written_at) VALUES
('acme/widgets',5,1,'completed',3,'completed','success','run','eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee',NULL,'2026-12-10 09:09:00','2026-12-10 09:11:00','run','2026-12-10 09:11:00','2026-12-10 09:11:00')`
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	const query = "SELECT job_count, run_only_count, observed_queue_seconds, observed_run_seconds, observed_unsplit_seconds, queue_missing_count, run_missing_count FROM events.issue_ci_waits(project = 'TL', issue_key = 'TL-92')"
	const want = "1\t1\t\\N\t420\t120\t2\t1"
	if got := timelineRows(t, store, query); got != want {
		t.Errorf("CI wait with missing inputs = %q, want %q", got, want)
	}
	changeCIHeadFilter(t, store, "head_sha != 'eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee'")
	if got := timelineRows(t, store, query); got == want {
		t.Errorf("control: excluding the review-only head still returned %q", got)
	} else {
		t.Logf("control: excluding the review-only head returned %q, not %q", got, want)
	}
}

// Open observations have no closed duration. In particular, a queued
// delivery's populated start time must not turn waiting into execution.
func issueCIWaitTracksQueuedStatus(t *testing.T, store *telemetrytest.Store) {
	ran := false
	for _, kind := range []string{"job", "run"} {
		t.Run(kind, func(t *testing.T) {
			if ran {
				resetEventRows(t, store)
			}
			ran = true
			f := newTimelineFixture(t)
			f.issue("TL-93", "issue.created", "2026-12-10T09:00:00Z", "2026-12-10T09:00:00Z", "in_progress", []string{"type:proof"}, nil, "")
			f.dispatch("TL-93", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": "acme/widgets", "number": 93, "to": "TL-93"})
			f.github("pull_request", "2026-12-10T09:00:00Z", map[string]any{
				"action": "opened", "number": 93,
				"pull_request": map[string]any{"number": 93, "state": "open", "head": map[string]any{"sha": "ffffffffffffffffffffffffffffffffffffffff", "ref": "work"}},
				"repository":   map[string]any{"full_name": "acme/widgets"}, "sender": map[string]any{"login": "octo"},
			})
			f.send(store)
			admin := store.Client(telemetrytest.Admin)
			if kind == "job" {
				const parent = `INSERT INTO events.ci_runs (repository,head_sha,run_id,run_attempt,action,action_rank,status,created_at,run_started_at,updated_at,received_at,written_at)
SELECT 'acme/widgets','ffffffffffffffffffffffffffffffffffffffff',99,1,'in_progress',2,'in_progress',now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 120 SECOND,now64(3),now64(3),now64(3)`
				if err := admin.Exec(t.Context(), parent); err != nil {
					t.Fatal(err)
				}
			}
			insert := func(action, status string, rank int) {
				t.Helper()
				var sql string
				if kind == "job" {
					sql = fmt.Sprintf(`INSERT INTO events.ci_jobs (repository,head_sha,run_id,run_attempt,job_id,action,action_rank,status,created_at,started_at,received_at,written_at)
SELECT 'acme/widgets','ffffffffffffffffffffffffffffffffffffffff',99,1,991,'%s',%d,'%s',now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 120 SECOND,now64(3),now64(3)`, action, rank, status)
				} else {
					sql = fmt.Sprintf(`INSERT INTO events.ci_runs (repository,head_sha,run_id,run_attempt,action,action_rank,status,created_at,run_started_at,updated_at,received_at,written_at)
SELECT 'acme/widgets','ffffffffffffffffffffffffffffffffffffffff',99,1,'%s',%d,'%s',now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 120 SECOND,now64(3),now64(3),now64(3)`, action, rank, status)
				}
				if err := admin.Exec(t.Context(), sql); err != nil {
					t.Fatal(err)
				}
			}
			queuedAction, runningRank := "queued", 3
			if kind == "run" {
				queuedAction, runningRank = "requested", 2
			}
			insert(queuedAction, "queued", 1)
			const jobOpen = "SELECT observed_queue_seconds, observed_run_seconds, open_count, still_running_count, end_missing_count, unknown_open_count, isNotNull(open_since) FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-93')"
			const runOpen = "SELECT observed_queue_seconds, observed_run_seconds, observed_unsplit_seconds, run_only_count, open_count, still_running_count, end_missing_count, unknown_open_count, isNotNull(open_since), queue_missing_count, run_missing_count, unsplit_missing_count FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-93')"
			query, want := jobOpen, "0\t0\t1\t1\t0\t0\t1"
			if kind == "run" {
				query, want = runOpen, "0\t0\t0\t1\t1\t1\t0\t0\t1\t0\t0\t0"
			}
			if got := timelineRows(t, store, query); got != want {
				t.Fatalf("%s queued: got %q, want %q", kind, got, want)
			}
			anchor := store.Query(t, telemetrytest.Admin, "SELECT toUnixTimestamp(now())")
			testwait.Until(t, "the ClickHouse clock to advance two seconds", func() (string, bool) {
				got := store.Query(t, telemetrytest.Admin, "SELECT toUInt8(toUnixTimestamp(now()) >= "+anchor+" + 2)")
				return got, got == "1"
			})
			if got := timelineRows(t, store, query); got != want {
				t.Errorf("%s open total moved with the clock: got %q, want %q", kind, got, want)
			}
			insert("in_progress", "in_progress", runningRank)
			if got := timelineRows(t, store, query); got != want {
				t.Errorf("%s in progress: got %q, want %q", kind, got, want)
			}
			if kind == "job" {
				const completed = `INSERT INTO events.ci_jobs (repository,head_sha,run_id,run_attempt,job_id,action,action_rank,status,created_at,started_at,completed_at,received_at,written_at)
SELECT 'acme/widgets','ffffffffffffffffffffffffffffffffffffffff',99,1,991,'completed',4,'completed',now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 60 SECOND,now64(3),now64(3),now64(3)`
				if err := admin.Exec(t.Context(), completed); err != nil {
					t.Fatal(err)
				}
				const closed = "SELECT observed_queue_seconds, observed_run_seconds, open_count FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-93')"
				if got := timelineRows(t, store, closed); got != "60\t60\t0" {
					t.Errorf("completed job: got %q, want 60 seconds queue, 60 run, and no open job", got)
				}
			} else {
				const rawOpen = "SELECT isNull(observed_elapsed_seconds) FROM events.issue_ci_runs(project = 'TL', issue_key = 'TL-93')"
				if got := timelineRows(t, store, rawOpen); got != "1" {
					t.Errorf("open workflow elapsed = %q, want NULL", got)
				}
				const completed = `INSERT INTO events.ci_runs (repository,head_sha,run_id,run_attempt,action,action_rank,status,created_at,run_started_at,updated_at,received_at,written_at)
SELECT 'acme/widgets','ffffffffffffffffffffffffffffffffffffffff',99,1,'completed',3,'completed',now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 60 SECOND,now64(3),now64(3)`
				if err := admin.Exec(t.Context(), completed); err != nil {
					t.Fatal(err)
				}
				const rawClosed = "SELECT observed_elapsed_seconds FROM events.issue_ci_runs(project = 'TL', issue_key = 'TL-93')"
				if got := timelineRows(t, store, rawClosed); got != "60" {
					t.Errorf("completed workflow elapsed = %q, want 60", got)
				}
				const closed = "SELECT isNull(observed_queue_seconds), isNull(observed_run_seconds), observed_unsplit_seconds, unsplit_missing_count FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-93')"
				if got := timelineRows(t, store, closed); got != "1\t1\t60\t0" {
					t.Errorf("completed jobless workflow: got %q, want an unsplit 60 seconds", got)
				}
				const skipped = `INSERT INTO events.ci_jobs (repository,head_sha,run_id,run_attempt,job_id,action,action_rank,status,conclusion,created_at,started_at,completed_at,received_at,written_at)
SELECT 'acme/widgets','ffffffffffffffffffffffffffffffffffffffff',100,1,992,'completed',4,'completed','skipped',now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 120 SECOND,now64(3),now64(3)`
				if err := admin.Exec(t.Context(), skipped); err != nil {
					t.Fatal(err)
				}
				const mixed = "SELECT isNull(observed_queue_seconds), isNull(observed_run_seconds), queue_missing_count, run_missing_count FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-93')"
				if got := timelineRows(t, store, mixed); got != "1\t1\t1\t1" {
					t.Errorf("skipped job with a jobless workflow = %q, want unknown queue/run and one missing interval each", got)
				}
			}
		})
	}
	t.Run("distinct jobs and attempts", func(t *testing.T) {
		if ran {
			resetEventRows(t, store)
		}
		f := newTimelineFixture(t)
		f.issue("TL-93", "issue.created", "2026-12-10T09:00:00Z", "2026-12-10T09:00:00Z", "in_progress", []string{"type:proof"}, nil, "")
		f.dispatch("TL-93", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": "acme/widgets", "number": 93, "to": "TL-93"})
		f.github("pull_request", "2026-12-10T09:00:00Z", map[string]any{
			"action": "opened", "number": 93,
			"pull_request": map[string]any{"number": 93, "state": "open", "head": map[string]any{"sha": "ffffffffffffffffffffffffffffffffffffffff", "ref": "work"}},
			"repository":   map[string]any{"full_name": "acme/widgets"}, "sender": map[string]any{"login": "octo"},
		})
		f.send(store)
		const runs = `INSERT INTO events.ci_runs_by_head (repository,head_sha,run_id,run_attempt,action_rank,status,created_at,run_started_at,updated_at,received_at)
SELECT 'acme/widgets','ffffffffffffffffffffffffffffffffffffffff',run_id,attempt,2,'in_progress',
    now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 120 SECOND,now64(3),now64(3)
FROM values('run_id UInt64, attempt UInt32',(123,1),(99,1),(99,2))`
		const job = `INSERT INTO events.ci_jobs_by_head (repository,head_sha,job_id,run_id,run_attempt,action_rank,status,created_at,started_at,received_at)
SELECT 'acme/widgets','ffffffffffffffffffffffffffffffffffffffff',99,123,1,3,'in_progress',now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 120 SECOND,now64(3)`
		for _, statement := range []string{runs, job} {
			if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
		}
		const query = "SELECT job_count, run_only_count, open_count, still_running_count, queue_missing_count, run_missing_count, unsplit_missing_count FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-93')"
		// Job 99 and both attempts of run 99 are three open observations.
		if got, want := timelineRows(t, store, query), "1\t2\t3\t3\t0\t0\t0"; got != want {
			t.Errorf("distinct open observations = %q, want %q", got, want)
		}
	})
}

// Open jobs older than six hours and workflows older than 35 days are flagged
// without adding their age to the closed-interval totals.
func TestIssueCIWaitMarksStaleOpenUnknown(t *testing.T) {
	cases := []struct {
		name, insert, query, want string
	}{
		{
			name: "queue",
			insert: `INSERT INTO events.ci_jobs (repository,head_sha,run_id,run_attempt,job_id,action,action_rank,status,created_at,started_at,received_at,written_at)
SELECT 'acme/widgets','9999999999999999999999999999999999999999',99,1,991,'queued',1,'queued',now64(3)-INTERVAL 25 HOUR,now64(3)-INTERVAL 25 HOUR,now64(3),now64(3)`,
			query: "SELECT observed_queue_seconds, observed_run_seconds, open_count, end_missing_count, isNotNull(open_since), queue_missing_count, run_missing_count FROM events.issue_ci_waits(project = 'TL', issue_key = 'TL-94')",
			want:  "0\t0\t1\t1\t1\t0\t0",
		},
		{
			name: "job",
			insert: `INSERT INTO events.ci_jobs (repository,head_sha,run_id,run_attempt,job_id,action,action_rank,status,created_at,started_at,received_at,written_at)
SELECT 'acme/widgets','9999999999999999999999999999999999999999',99,1,991,'in_progress',3,'in_progress',now64(3)-INTERVAL 6 DAY-INTERVAL 60 SECOND,now64(3)-INTERVAL 6 DAY,now64(3),now64(3)`,
			query: "SELECT observed_queue_seconds, observed_run_seconds, open_count, end_missing_count, isNotNull(open_since), queue_missing_count, run_missing_count FROM events.issue_ci_waits(project = 'TL', issue_key = 'TL-94')",
			want:  "0\t0\t1\t1\t1\t0\t0",
		},
		{
			name: "workflow",
			insert: `INSERT INTO events.ci_runs (repository,head_sha,run_id,run_attempt,action,action_rank,status,created_at,run_started_at,updated_at,received_at,written_at)
SELECT 'acme/widgets','9999999999999999999999999999999999999999',99,1,'in_progress',2,'in_progress',now64(3)-INTERVAL 36 DAY,now64(3)-INTERVAL 36 DAY,now64(3),now64(3),now64(3)`,
			query: "SELECT observed_queue_seconds, observed_run_seconds, observed_unsplit_seconds, open_count, end_missing_count, unsplit_missing_count, isNull(unsplit_share) FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-94')",
			want:  "0\t0\t0\t1\t1\t0\t1",
		},
		{
			name: "workflow completed without end",
			insert: `INSERT INTO events.ci_runs (repository,head_sha,run_id,run_attempt,action,action_rank,status,created_at,run_started_at,updated_at,received_at,written_at)
SELECT 'acme/widgets','9999999999999999999999999999999999999999',99,1,'completed',3,'completed',now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 120 SECOND,NULL,now64(3),now64(3)`,
			query: "SELECT open_count, end_missing_count, queue_missing_count, run_missing_count, unsplit_missing_count FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-94')",
			want:  "1\t1\t0\t0\t0",
		},
	}
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	reset := false
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if reset {
				resetEventRows(t, store)
			}
			reset = true
			f := newTimelineFixture(t)
			f.issue("TL-94", "issue.created", "2026-12-10T09:00:00Z", "2026-12-10T09:00:00Z", "in_progress", []string{"type:proof"}, nil, "")
			f.dispatch("TL-94", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": "acme/widgets", "number": 94, "to": "TL-94"})
			f.github("pull_request", "2026-12-10T09:00:00Z", map[string]any{
				"action": "opened", "number": 94,
				"pull_request": map[string]any{"number": 94, "state": "open", "head": map[string]any{"sha": "9999999999999999999999999999999999999999", "ref": "work"}},
				"repository":   map[string]any{"full_name": "acme/widgets"}, "sender": map[string]any{"login": "octo"},
			})
			f.send(store)
			if err := store.Client(telemetrytest.Admin).Exec(t.Context(), tc.insert); err != nil {
				t.Fatal(err)
			}
			if got := timelineRows(t, store, tc.query); got != tc.want {
				t.Errorf("stale %s: got %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}

// An oversize later delivery makes an open end unknown, even when its marker
// has neither a head SHA nor a workflow attempt. An earlier marker must not.
func TestIssueCIWaitTreatsLaterMarkerAsUnknown(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	for i, kind := range []string{"job", "run"} {
		t.Run(kind, func(t *testing.T) {
			if i != 0 {
				resetEventRows(t, store)
			}
			f := newTimelineFixture(t)
			f.issue("TL-95", "issue.created", "2026-12-10T09:00:00Z", "2026-12-10T09:00:00Z", "in_progress", []string{"type:proof"}, nil, "")
			f.dispatch("TL-95", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": "acme/widgets", "number": 95, "to": "TL-95"})
			f.github("pull_request", "2026-12-10T09:00:00Z", map[string]any{
				"action": "opened", "number": 95,
				"pull_request": map[string]any{"number": 95, "state": "open", "head": map[string]any{"sha": "8888888888888888888888888888888888888888", "ref": "work"}},
				"repository":   map[string]any{"full_name": "acme/widgets"}, "sender": map[string]any{"login": "octo"},
			})
			f.send(store)
			target, idFilter := "events.ci_jobs_by_head", "job_id = 991"
			delayed := `INSERT INTO events.ci_jobs (repository,head_sha,run_id,run_attempt,job_id,action,action_rank,status,created_at,started_at,received_at,written_at)
SELECT 'acme/widgets','8888888888888888888888888888888888888888',99,1,991,'queued',1,'queued',now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 120 SECOND,now64(3),now64(3)`
			replayed := `INSERT INTO events.ci_jobs (repository,head_sha,run_id,run_attempt,job_id,action,action_rank,status,created_at,started_at,received_at,written_at)
SELECT 'acme/widgets','8888888888888888888888888888888888888888',99,1,991,'in_progress',3,'in_progress',now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 120 SECOND,now64(3),now64(3)`
			earlyAction := "queued"
			event, objectID := "workflow_job", 991
			insert := `INSERT INTO events.ci_jobs (repository,head_sha,run_id,run_attempt,job_id,action,action_rank,status,created_at,started_at,received_at,written_at)
SELECT 'acme/widgets','8888888888888888888888888888888888888888',99,1,991,'in_progress',3,'in_progress',now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 30 SECOND,now64(3)`
			openQuery := "SELECT superseded, open_count, end_missing_count FROM events.issue_ci_jobs(project = 'TL', issue_key = 'TL-95') INNER JOIN events.issue_ci_waits(project = 'TL', issue_key = 'TL-95') USING (project, issue_key, repo, number)"
			unknownQuery := openQuery
			openWant := "0\t1\t0"
			if kind == "run" {
				event, objectID = "workflow_run", 99
				earlyAction = "requested"
				target, idFilter = "events.ci_runs_by_head", "run_id = 99"
				delayed = `INSERT INTO events.ci_runs (repository,head_sha,run_id,run_attempt,action,action_rank,status,created_at,run_started_at,updated_at,received_at,written_at)
SELECT 'acme/widgets','8888888888888888888888888888888888888888',99,2,'requested',1,'queued',now64(3)-INTERVAL 1 DAY,now64(3)-INTERVAL 120 SECOND,now64(3),now64(3),now64(3)`
				replayed = `INSERT INTO events.ci_runs (repository,head_sha,run_id,run_attempt,action,action_rank,status,created_at,run_started_at,updated_at,received_at,written_at)
SELECT 'acme/widgets','8888888888888888888888888888888888888888',99,2,'in_progress',2,'in_progress',now64(3)-INTERVAL 1 DAY,now64(3)-INTERVAL 120 SECOND,now64(3),now64(3),now64(3)`
				insert = `INSERT INTO events.ci_runs (repository,head_sha,run_id,run_attempt,action,action_rank,status,created_at,run_started_at,updated_at,received_at,written_at)
SELECT 'acme/widgets','8888888888888888888888888888888888888888',99,2,'in_progress',2,'in_progress',now64(3)-INTERVAL 1 DAY,now64(3)-INTERVAL 120 SECOND,now64(3),now64(3)-INTERVAL 30 SECOND,now64(3)`
				openQuery = "SELECT superseded, open_count, end_missing_count FROM events.issue_ci_runs(project = 'TL', issue_key = 'TL-95') INNER JOIN events.issue_ci_waits(project = 'TL', issue_key = 'TL-95') USING (project, issue_key, repo, number)"
				unknownQuery = openQuery
				openWant = "0\t1\t0"
			}
			admin := store.Client(telemetrytest.Admin)
			if err := admin.Exec(t.Context(), "SYSTEM STOP MERGES "+target); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				if err := admin.Exec(ctx, "SYSTEM START MERGES "+target); err != nil {
					t.Errorf("restart merges on %s: %v", target, err)
				}
			})
			if err := admin.Exec(t.Context(), insert); err != nil {
				t.Fatal(err)
			}
			marker := func(id, action, at string) {
				t.Helper()
				sql := fmt.Sprintf(`INSERT INTO events.ci_markers (repository,delivery_id,event,object_id,action,head_sha,body_bytes,reason,received_at,project_key,written_at)
SELECT 'acme/widgets','%s','%s',%d,'%s','',1,'oversize',%s,'',now64(3)`, id, event, objectID, action, at)
				if err := admin.Exec(t.Context(), sql); err != nil {
					t.Fatal(err)
				}
			}
			marker("early", earlyAction, "now64(3)-INTERVAL 180 SECOND")
			if got := timelineRows(t, store, openQuery); got != openWant {
				t.Errorf("%s with an earlier marker: got %q, want %q", kind, got, openWant)
			}
			if kind == "run" {
				marker("previous-attempt", "completed", "now64(3)-INTERVAL 180 SECOND")
				if got := timelineRows(t, store, openQuery); got != openWant {
					t.Errorf("an earlier attempt's marker hid the current run: got %q", got)
				}
			}
			marker("lower-late", earlyAction, "now64(3)-INTERVAL 10 SECOND")
			if got := timelineRows(t, store, openQuery); got != openWant {
				t.Errorf("%s with a later lower-rank marker: got %q, want %q", kind, got, openWant)
			}
			marker("same-late", "in_progress", "now64(3)-INTERVAL 8 SECOND")
			sameWant := "1\t1\t0"
			if got := timelineRows(t, store, unknownQuery); got != sameWant {
				t.Errorf("%s with a later non-completion marker: got %q, want %q", kind, got, sameWant)
			}
			// A run marker has no attempt, so a superseded run stays unknown;
			// a job's completion marker flags its missing end.
			marker("late", "completed", "now64(3)-INTERVAL 5 SECOND")
			lateWant := "1\t1\t1"
			if kind == "run" {
				lateWant = "1\t1\t0"
			}
			if got := timelineRows(t, store, unknownQuery); got != lateWant {
				t.Errorf("%s with a later marker: got %q, want %q", kind, got, lateWant)
			}
			if kind == "run" {
				const unknown = "SELECT unknown_open_count FROM events.issue_ci_waits(project = 'TL', issue_key = 'TL-95')"
				if got := timelineRows(t, store, unknown); got != "1" {
					t.Errorf("superseded open run: got %q unknown observations, want 1", got)
				}
			}
			if err := admin.Exec(t.Context(), delayed); err != nil {
				t.Fatal(err)
			}
			if got := count(t, store, "SELECT count() FROM "+target+" WHERE repository = 'acme/widgets' AND "+idFilter); got < 2 {
				t.Fatalf("delayed-delivery control saw %d rows, want at least two unmerged actions", got)
			}
			control := "SELECT toUInt8(max(received_at) > (SELECT max(received_at) FROM events.ci_markers WHERE repository = 'acme/widgets' AND event = '" + event + "')) FROM " + target + " WHERE repository = 'acme/widgets' AND " + idFilter
			if got := store.Query(t, telemetrytest.Admin, control); got != "1" {
				t.Fatalf("delayed-delivery control = %q, want the old max-time rule to miss the later marker", got)
			}
			t.Logf("control: %s's old max-delivery-time rule would miss the later marker", kind)
			if got := timelineRows(t, store, unknownQuery); got != lateWant {
				t.Errorf("%s after a delayed lower-rank delivery: got %q, want the marker to stay effective", kind, got)
			}
			if err := admin.Exec(t.Context(), replayed); err != nil {
				t.Fatal(err)
			}
			if got := timelineRows(t, store, unknownQuery); got != lateWant {
				t.Errorf("%s after a delayed same-rank delivery: got %q, want the completed marker to stay effective", kind, got)
			}
		})
	}
}

// Thousands of distinct boundaries must still produce a union within the
// dispatch reader's time and memory limits.
func issueCIWaitUnionsManyJobs(t *testing.T, store *telemetrytest.Store) {
	f := newTimelineFixture(t)
	f.issue("TL-97", "issue.created", "2026-12-10T09:00:00Z", "2026-12-10T09:00:00Z", "in_progress", []string{"type:proof"}, nil, "")
	f.dispatch("TL-97", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": "a/target", "number": 97, "to": "TL-97"})
	f.github("pull_request", "2026-12-10T09:00:00Z", map[string]any{
		"action": "opened", "number": 97,
		"pull_request": map[string]any{"number": 97, "state": "open", "head": map[string]any{"sha": "7777777777777777777777777777777777777777", "ref": "work"}},
		"repository":   map[string]any{"full_name": "a/target"}, "sender": map[string]any{"login": "octo"},
	})
	f.send(store)
	const insert = `INSERT INTO events.ci_jobs_by_head (repository,head_sha,job_id,run_id,run_attempt,action_rank,status,conclusion,name,created_at,started_at,completed_at,received_at)
SELECT 'a/target','7777777777777777777777777777777777777777',number+1,number+1,1,4,'completed','success','job',
    toDateTime64('2026-12-10 09:00:00',3,'UTC')+toIntervalSecond(number*2),
    toDateTime64('2026-12-10 09:00:00',3,'UTC')+toIntervalSecond(number*2+1),
    toDateTime64('2026-12-10 09:00:00',3,'UTC')+toIntervalSecond(number*2+2),now64(3)
FROM numbers(8000)`
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), insert); err != nil {
		t.Fatal(err)
	}
	const query = "SELECT job_count, observed_queue_seconds, observed_run_seconds, observed_unsplit_seconds FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-97')"
	if got, want := timelineRows(t, store, query), "8000\t8000\t8000\t0"; got != want {
		t.Errorf("many-job union = %q, want %q", got, want)
	}
}

// A public issue may credit both public and private repositories. Its public
// PR rows stay visible, but the combined total must not expose private time.
func issueCIWaitPublicTotalHidesPrivateJobs(t *testing.T, store *telemetrytest.Store) {
	f := newTimelineFixture(t)
	f.issue("TL-98", "issue.created", "2026-12-10T09:00:00Z", "2026-12-10T09:00:00Z", "in_progress", []string{"type:proof"}, nil, "")
	for _, pr := range []struct {
		repo, sha string
		number    int
	}{
		{"acme/public", "6666666666666666666666666666666666666666", 1},
		{"acme/private", "5555555555555555555555555555555555555555", 2},
	} {
		f.dispatch("TL-98", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": pr.repo, "number": pr.number, "to": "TL-98"})
		f.github("pull_request", "2026-12-10T09:00:00Z", map[string]any{
			"action": "opened", "number": pr.number,
			"pull_request": map[string]any{"number": pr.number, "state": "open", "head": map[string]any{"sha": pr.sha, "ref": "work"}},
			"repository":   map[string]any{"full_name": pr.repo}, "sender": map[string]any{"login": "octo"},
		})
	}
	f.send(store)
	if got := timelineRows(t, store, "SELECT repo FROM events.issue_ci_waits(project = 'TL', issue_key = 'TL-98')"); got != "" {
		t.Fatalf("credited pulls with no CI observations: got %q, want no rows", got)
	}
	const insert = `INSERT INTO events.ci_jobs_by_head (repository,head_sha,job_id,run_id,run_attempt,action_rank,status,conclusion,name,created_at,started_at,completed_at,received_at) VALUES
('acme/public','6666666666666666666666666666666666666666',1,1,1,4,'completed','success','public','2026-12-10 09:00:00','2026-12-10 09:01:00','2026-12-10 09:02:00','2026-12-10 09:02:00'),
('acme/private','5555555555555555555555555555555555555555',2,2,1,4,'completed','success','private','2026-12-10 09:00:00','2026-12-10 09:01:00','2026-12-10 09:02:00','2026-12-10 09:02:00')`
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), insert); err != nil {
		t.Fatal(err)
	}
	const runs = `INSERT INTO events.ci_runs_by_head (repository,head_sha,run_id,run_attempt,action_rank,status,created_at,run_started_at,updated_at,received_at) VALUES
('acme/public','6666666666666666666666666666666666666666',1,1,3,'completed','2026-12-10 09:00:00','2026-12-10 09:01:00','2026-12-10 09:02:00','2026-12-10 09:02:00'),
('acme/private','5555555555555555555555555555555555555555',2,1,3,'completed','2026-12-10 09:00:00','2026-12-10 09:01:00','2026-12-10 09:02:00','2026-12-10 09:02:00')`
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), runs); err != nil {
		t.Fatal(err)
	}
	refreshCI(t, store)
	const query = "SELECT (SELECT count() FROM events.issue_ci_jobs_public(project = 'TL', issue_key = 'TL-98')), (SELECT count() FROM events.issue_ci_totals_public WHERE project = 'TL' AND issue_key = 'TL-98')"
	publicRepos := func(view string) string {
		if view == "issue_ci_waits" {
			return "SELECT repo FROM events.issue_ci_waits_public WHERE project = 'TL' AND issue_key = 'TL-98' ORDER BY repo"
		}
		return "SELECT repo FROM events." + view + "_public(project = 'TL', issue_key = 'TL-98') ORDER BY repo"
	}
	snapshot := func(eventID uint64, private bool) {
		t.Helper()
		projects := []telemetry.Visibility{{Project: "TL", EventID: eventID, Visibility: model.ProjectPublic, Repositories: []string{"acme/public", "acme/private"}}}
		if private {
			projects = append(projects, telemetry.Visibility{Project: "PV", EventID: eventID, Visibility: "private", Repositories: []string{"acme/private"}})
		}
		if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), projects); err != nil {
			t.Fatal(err)
		}
	}
	snapshot(95001, false)
	if got := store.Query(t, telemetrytest.Reader, query); got != "2\t1" {
		t.Errorf("public control: got %q, want both jobs and one total", got)
	}
	for _, view := range []string{"issue_ci_waits", "issue_ci_runs", "pull_request_heads"} {
		query := publicRepos(view)
		if got := store.Query(t, telemetrytest.Reader, query); got != "acme/private\nacme/public" {
			t.Errorf("%s public control: got %q, want both repositories", view, got)
		}
	}
	snapshot(95002, true)
	if got := store.Query(t, telemetrytest.Reader, query); got != "1\t0" {
		t.Errorf("mixed visibility: got %q, want one public job and no total", got)
	}
	for _, view := range []string{"issue_ci_waits", "issue_ci_runs", "pull_request_heads"} {
		args := "(project = 'TL', issue_key = 'TL-98') ORDER BY repo"
		if got := store.Query(t, telemetrytest.Reader, publicRepos(view)); got != "acme/public" {
			t.Errorf("%s mixed visibility: got %q, want only acme/public", view, got)
		}
		if got := timelineRows(t, store, "SELECT repo FROM events."+view+args); got != "acme/private\nacme/public" {
			t.Errorf("%s private control: got %q, want both repositories", view, got)
		}
	}
}

// At tied boundaries, running time wins over unsplit time, which wins over
// queueing. Zero-length jobs add no time.
func issueCIWaitUnsplitOverlap(t *testing.T, store *telemetrytest.Store) {
	f := newTimelineFixture(t)
	f.issue("TL-99", "issue.created", "2026-12-10T09:00:00Z", "2026-12-10T09:00:00Z", "in_progress", []string{"type:proof"}, nil, "")
	f.dispatch("TL-99", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": "a/target", "number": 99, "to": "TL-99"})
	f.github("pull_request", "2026-12-10T09:00:00Z", map[string]any{
		"action": "opened", "number": 99,
		"pull_request": map[string]any{"number": 99, "state": "open", "head": map[string]any{"sha": "4444444444444444444444444444444444444444", "ref": "work"}},
		"repository":   map[string]any{"full_name": "a/target"}, "sender": map[string]any{"login": "octo"},
	})
	f.send(store)
	const jobs = `INSERT INTO events.ci_jobs_by_head (repository,head_sha,job_id,run_id,run_attempt,action_rank,status,conclusion,name,created_at,started_at,completed_at,received_at) VALUES
('a/target','4444444444444444444444444444444444444444',1,1,1,4,'completed','success','one','2026-12-10 09:00:00','2026-12-10 09:00:10','2026-12-10 09:00:20','2026-12-10 09:00:20'),
('a/target','4444444444444444444444444444444444444444',2,2,1,4,'completed','success','two','2026-12-10 09:00:05','2026-12-10 09:00:15','2026-12-10 09:00:25','2026-12-10 09:00:25'),
('a/target','4444444444444444444444444444444444444444',3,3,1,4,'completed','success','zero','2026-12-10 09:00:10','2026-12-10 09:00:10','2026-12-10 09:00:10','2026-12-10 09:00:10')`
	const runs = `INSERT INTO events.ci_runs_by_head (repository,head_sha,run_id,run_attempt,action_rank,status,conclusion,name,created_at,run_started_at,updated_at,received_at) VALUES
('a/target','4444444444444444444444444444444444444444',101,1,3,'completed','success','unseen one',NULL,'2026-12-10 09:00:05','2026-12-10 09:00:12','2026-12-10 09:00:12'),
('a/target','4444444444444444444444444444444444444444',102,1,3,'completed','success','unseen two',NULL,'2026-12-10 09:00:12','2026-12-10 09:00:22','2026-12-10 09:00:22')`
	for _, statement := range []string{jobs, runs} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	const query = "SELECT job_count, run_only_count, observed_queue_seconds, observed_run_seconds, observed_unsplit_seconds, round(unsplit_share, 2), queue_missing_count, run_missing_count FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-99')"
	if got, want := timelineRows(t, store, query), "3\t2\t5\t15\t5\t0.2\t2\t2"; got != want {
		t.Errorf("overlap union = %q, want %q", got, want)
	}
}

// An open job's parent is its own attempt on the same head. A finished parent
// or a six-hour-old job is flagged separately from a still-running parent.
func issueCIWaitClassifiesOpenParentAttempt(t *testing.T, store *telemetrytest.Store) {
	f := newTimelineFixture(t)
	f.issue("TL-100", "issue.created", "2026-12-10T09:00:00Z", "2026-12-10T09:00:00Z", "in_progress", []string{"type:proof"}, nil, "")
	f.dispatch("TL-100", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": "a/target", "number": 100, "to": "TL-100"})
	f.github("pull_request", "2026-12-10T09:00:00Z", map[string]any{
		"action": "opened", "number": 100,
		"pull_request": map[string]any{"number": 100, "state": "open", "head": map[string]any{"sha": "3333333333333333333333333333333333333333", "ref": "work"}},
		"repository":   map[string]any{"full_name": "a/target"}, "sender": map[string]any{"login": "octo"},
	})
	f.send(store)
	const jobs = `INSERT INTO events.ci_jobs_by_head (repository,head_sha,job_id,run_id,run_attempt,action_rank,status,created_at,started_at,completed_at,received_at)
SELECT 'a/target','3333333333333333333333333333333333333333',job_id,run_id,attempt,3,'in_progress',
    now64(3)-toIntervalSecond(age+60),now64(3)-toIntervalSecond(age),NULL,now64(3)
FROM values('job_id UInt64, run_id UInt64, attempt UInt32, age UInt32',(1,101,1,120),(2,102,1,120),(3,103,1,120),(4,104,2,120),(5,105,1,21601),(6,106,1,21540),(7,107,1,120),(8,108,2,120))`
	const parents = `INSERT INTO events.ci_runs_by_head (repository,head_sha,run_id,run_attempt,action_rank,status,created_at,run_started_at,updated_at,received_at)
SELECT 'a/target','3333333333333333333333333333333333333333',run_id,attempt,rank,status,
    now64(3)-INTERVAL 120 SECOND,now64(3)-INTERVAL 120 SECOND,now64(3),now64(3)
FROM values('run_id UInt64, attempt UInt32, rank UInt8, status String',(102,1,2,'in_progress'),(103,1,3,'completed'),(104,1,3,'completed'),(105,1,2,'in_progress'),(106,1,2,'in_progress'),(107,1,2,'in_progress'),(108,2,2,'in_progress'))`
	const markers = `INSERT INTO events.ci_markers (repository,delivery_id,event,object_id,action,head_sha,body_bytes,reason,received_at,project_key,written_at)
SELECT 'a/target',delivery,'workflow_run',run_id,'completed','',1,'oversize',now64(3)-toIntervalSecond(age),'',now64(3)
FROM values('delivery String, run_id UInt64, age UInt32',('current',107,10),('prior',108,180))`
	for _, statement := range []string{jobs, parents, markers} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	const open = "SELECT job_id, open_state, isNotNull(open_start) FROM events.issue_ci_jobs(project = 'TL', issue_key = 'TL-100') ORDER BY job_id"
	const want = "1\tunknown\t1\n2\tstill_running\t1\n3\tend_missing\t1\n4\tunknown\t1\n5\tend_missing\t1\n6\tstill_running\t1\n7\tend_missing\t1\n8\tstill_running\t1"
	if got := timelineRows(t, store, open); got != want {
		t.Errorf("open jobs = %q, want %q", got, want)
	}
	const totals = "SELECT observed_queue_seconds, observed_run_seconds, open_count, still_running_count, end_missing_count, unknown_open_count, isNotNull(open_since) FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-100')"
	// Run 104 attempt 1 has no captured job, so its queue/run split is unknown.
	if got, want := timelineRows(t, store, totals), "\\N\t\\N\t8\t3\t3\t2\t1"; got != want {
		t.Errorf("open totals = %q, want %q", got, want)
	}
}

// Skipped and cancelled-before-start jobs did not run, even without an end.
// GitHub gives a job cancelled in the queue, or failed before a runner took
// it, a start equal to its creation and no runner: a rule that reads only
// timestamps counts the queued seconds of jobs 2 and 11 as execution, and the
// totals fail. A job that ran with a different conclusion and an end before
// its start is invalid, not a zero-duration run.
func issueCIWaitClassifiesNonRunningAndInvalid(t *testing.T, store *telemetrytest.Store) {
	f := newTimelineFixture(t)
	f.issue("TL-101", "issue.created", "2026-12-10T09:00:00Z", "2026-12-10T09:00:00Z", "in_progress", []string{"type:proof"}, nil, "")
	f.dispatch("TL-101", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": "a/target", "number": 101, "to": "TL-101"})
	f.github("pull_request", "2026-12-10T09:00:00Z", map[string]any{
		"action": "opened", "number": 101,
		"pull_request": map[string]any{"number": 101, "state": "open", "head": map[string]any{"sha": "2222222222222222222222222222222222222222", "ref": "work"}},
		"repository":   map[string]any{"full_name": "a/target"}, "sender": map[string]any{"login": "octo"},
	})
	f.dispatch("TL-101", "issue.pull_request_attribution_changed", "2026-12-10T09:00:00Z", daemon, map[string]any{"repo": "a/target", "number": 102, "to": "TL-101"})
	f.github("pull_request", "2026-12-10T09:00:00Z", map[string]any{
		"action": "opened", "number": 102,
		"pull_request": map[string]any{"number": 102, "state": "open", "head": map[string]any{"sha": "1111111111111111111111111111111111111111", "ref": "skipped"}},
		"repository":   map[string]any{"full_name": "a/target"}, "sender": map[string]any{"login": "octo"},
	})
	f.send(store)
	const jobs = `INSERT INTO events.ci_jobs_by_head (repository,head_sha,job_id,run_id,run_attempt,action_rank,status,conclusion,name,runner_name,created_at,started_at,completed_at,received_at) VALUES
('a/target','2222222222222222222222222222222222222222',1,1,1,4,'completed','skipped','skipped','','2026-12-10 09:00:10','2026-12-10 09:00:10','2026-12-10 09:00:00','2026-12-10 09:00:20'),
('a/target','2222222222222222222222222222222222222222',2,2,1,4,'completed','cancelled','cancelled in the queue','','2026-12-10 09:00:00','2026-12-10 09:00:00','2026-12-10 09:00:20','2026-12-10 09:00:20'),
('a/target','2222222222222222222222222222222222222222',3,3,1,4,'completed','cancelled','cancelled after start','runner-3','2026-12-10 09:00:00','2026-12-10 09:00:05','2026-12-10 09:00:10','2026-12-10 09:00:20'),
('a/target','2222222222222222222222222222222222222222',4,4,1,4,'completed','failure','invalid','runner-4','2026-12-10 09:00:00','2026-12-10 09:00:15','2026-12-10 09:00:14','2026-12-10 09:00:20'),
('a/target','2222222222222222222222222222222222222222',5,5,1,3,'in_progress','','open','runner-5','2026-12-10 09:00:00','2026-12-10 09:00:05',NULL,'2026-12-10 09:00:20'),
('a/target','2222222222222222222222222222222222222222',6,6,1,4,'completed','skipped','skipped with ordered timestamps','','2026-12-10 09:00:00','2026-12-10 09:00:00','2026-12-10 09:00:01','2026-12-10 09:00:20'),
('a/target','1111111111111111111111111111111111111111',7,7,1,4,'completed','skipped','only skipped','','2026-12-10 09:00:00','2026-12-10 09:00:00','2026-12-10 09:00:01','2026-12-10 09:00:20'),
('a/target','2222222222222222222222222222222222222222',8,8,1,4,'completed','skipped','skipped without end','','2026-12-10 09:00:00',NULL,NULL,'2026-12-10 09:00:20'),
('a/target','2222222222222222222222222222222222222222',9,9,1,4,'completed','cancelled','cancelled without start or end','','2026-12-10 09:00:00',NULL,NULL,'2026-12-10 09:00:20'),
('a/target','2222222222222222222222222222222222222222',10,10,1,4,'completed','success','end missing','runner-10','2026-12-10 09:00:00','2026-12-10 09:00:05',NULL,'2026-12-10 09:00:20'),
('a/target','2222222222222222222222222222222222222222',11,11,1,4,'completed','failure','failed in the queue','','2026-12-10 09:00:00','2026-12-10 09:00:00','2026-12-10 09:00:30','2026-12-10 09:00:30')`
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), jobs); err != nil {
		t.Fatal(err)
	}
	const details = "SELECT job_id, did_not_run, invalid_run, is_open FROM events.issue_ci_jobs(project = 'TL', issue_key = 'TL-101') WHERE number = 101 ORDER BY job_id"
	const wantDetails = "1\t1\t0\t0\n2\t1\t0\t0\n3\t0\t0\t0\n4\t0\t1\t0\n5\t0\t0\t1\n6\t1\t0\t0\n8\t1\t0\t0\n9\t1\t0\t0\n10\t0\t0\t1\n11\t1\t0\t0"
	if got := timelineRows(t, store, details); got != wantDetails {
		t.Errorf("job outcomes = %q, want %q", got, wantDetails)
	}
	const times = "SELECT job_id, observed_queue_seconds, observed_run_seconds FROM events.issue_ci_jobs(project = 'TL', issue_key = 'TL-101') WHERE number = 101 ORDER BY job_id"
	const wantTimes = "1\t\\N\t0\n2\t20\t0\n3\t5\t5\n4\t15\t\\N\n5\t\\N\t\\N\n6\t\\N\t0\n8\t\\N\t0\n9\t\\N\t0\n10\t\\N\t\\N\n11\t30\t0"
	if got := timelineRows(t, store, times); got != wantTimes {
		t.Errorf("per-job queue and run times = %q, want %q", got, wantTimes)
	}
	const totals = "SELECT observed_queue_seconds, observed_run_seconds, did_not_run_count, invalid_run_count, open_count, run_missing_count FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-101')"
	if got, want := timelineRows(t, store, totals), "25\t5\t7\t1\t2\t0"; got != want {
		t.Errorf("job outcome totals = %q, want %q", got, want)
	}
	const skippedOnly = "SELECT observed_queue_seconds, observed_run_seconds, did_not_run_count, run_missing_count FROM events.issue_ci_waits(project = 'TL', issue_key = 'TL-101') WHERE number = 102"
	if got, want := timelineRows(t, store, skippedOnly), "0\t0\t1\t0"; got != want {
		t.Errorf("only skipped jobs = %q, want %q", got, want)
	}
	const missing = "SELECT isNull(observed_queue_seconds), queue_missing_count, run_missing_count FROM events.issue_ci_waits(project = 'TL', issue_key = 'TL-101') WHERE number = 102"
	if got := timelineRows(t, store, missing); got != "0\t0\t0" {
		t.Errorf("skipped-only queue = %q, want zero queue and no missing intervals", got)
	}
	const incomplete = `INSERT INTO events.ci_jobs_by_head (repository,head_sha,job_id,run_id,run_attempt,action_rank,status,conclusion,name,runner_name,created_at,started_at,completed_at,received_at) VALUES
('a/target','1111111111111111111111111111111111111111',12,12,1,4,'completed','failure','no creation','',NULL,NULL,'2026-12-10 09:00:10','2026-12-10 09:00:20'),
('a/target','1111111111111111111111111111111111111111',13,13,1,4,'completed','cancelled','no end','','2026-12-10 09:00:00',NULL,NULL,'2026-12-10 09:00:20'),
('a/target','1111111111111111111111111111111111111111',14,14,1,4,'completed','cancelled','end before creation','','2026-12-10 09:00:20',NULL,'2026-12-10 09:00:10','2026-12-10 09:00:20'),
('a/target','1111111111111111111111111111111111111111',15,15,1,4,'completed','skipped','skipped without end','','2026-12-10 09:00:00',NULL,NULL,'2026-12-10 09:00:20')`
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), incomplete); err != nil {
		t.Fatal(err)
	}
	if got := timelineRows(t, store, missing); got != "1\t3\t0" {
		t.Errorf("incomplete non-skipped jobs = %q, want unknown queue, 3 missing queues and 0 missing runs", got)
	}
}

func addCIAttemptFixture(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	f := newTimelineFixture(t)
	recordCIAttemptFixture(f, 120, "1111111111111111111111111111111111111111")
	f.send(store)
}

func recordCIAttemptFixture(f *timelineFixture, number int, head string) {
	const when = "2026-12-10T09:00:00Z"
	issue := fmt.Sprintf("TL-%d", number)
	f.issue(issue, "issue.created", when, when, "in_progress", []string{"type:proof"}, nil, "")
	f.dispatch(issue, "issue.pull_request_attribution_changed", when, daemon, map[string]any{"repo": "a/target", "number": number, "to": issue})
	f.github("pull_request", when, map[string]any{
		"action": "opened", "number": number,
		"pull_request": map[string]any{"number": number, "state": "open", "head": map[string]any{"sha": head, "ref": "work"}},
		"repository":   map[string]any{"full_name": "a/target"}, "sender": map[string]any{"login": "octo"},
	})
}

// An unknown attempt is not proof that a workflow has no jobs.
func issueCIWaitUnknownAttemptDoesNotInventJoblessTime(t *testing.T, store *telemetrytest.Store) {
	cases := []struct {
		name                   string
		jobAttempt, runAttempt int
		want                   string
	}{
		{"unknown job", 0, 1, "1\t0\t5\t5\t0\t0\t0"},
		{"unknown run", 1, 0, "1\t0\t5\t5\t0\t0\t0"},
		{"both unknown", 0, 0, "1\t0\t5\t5\t0\t0\t0"},
		{"different known attempts", 2, 1, "1\t1\t0\t5\t5\t1\t1"},
	}
	const jobs = `INSERT INTO events.ci_jobs (repository,head_sha,job_id,run_id,run_attempt,action,action_rank,status,created_at,started_at,completed_at,received_at,written_at) VALUES `
	const runs = `INSERT INTO events.ci_runs (repository,head_sha,run_id,run_attempt,action,action_rank,status,created_at,run_started_at,updated_at,received_at,written_at) VALUES `
	f := newTimelineFixture(t)
	jobRows, runRows := make([]string, 0, len(cases)), make([]string, 0, len(cases))
	for i, tc := range cases {
		id := 120 + i
		head := fmt.Sprintf("%040x", id)
		recordCIAttemptFixture(f, id, head)
		jobRows = append(jobRows, fmt.Sprintf(`('a/target','%s',%d,%d,%d,'completed',4,'completed','2026-12-10 09:00:00','2026-12-10 09:00:05','2026-12-10 09:00:10','2026-12-10 09:00:10','2026-12-10 09:00:10')`, head, id, id, tc.jobAttempt))
		runRows = append(runRows, fmt.Sprintf(`('a/target','%s',%d,%d,'completed',3,'completed','2026-12-10 09:00:00','2026-12-10 09:00:00','2026-12-10 09:00:10','2026-12-10 09:00:10','2026-12-10 09:00:10')`, head, id, tc.runAttempt))
	}
	f.send(store)
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range []string{jobs + strings.Join(jobRows, ","), runs + strings.Join(runRows, ",")} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const query = "SELECT job_count, run_only_count, observed_queue_seconds, observed_run_seconds, observed_unsplit_seconds, queue_missing_count, run_missing_count FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-%d')"
			if got := timelineRows(t, store, fmt.Sprintf(query, 120+i)); got != tc.want {
				t.Errorf("CI totals = %q, want %q", got, tc.want)
			}
		})
	}
}

// A run delivery without an attempt and a completion for the same start are one attempt.
func issueCIWaitReconcilesRunAttemptByStart(t *testing.T, store *telemetrytest.Store) {
	addCIAttemptFixture(t, store)
	admin := store.Client(telemetrytest.Admin)
	const runs = `INSERT INTO events.ci_runs (repository,head_sha,run_id,run_attempt,action,action_rank,status,created_at,run_started_at,updated_at,received_at,written_at) VALUES
('a/target','1111111111111111111111111111111111111111',10,0,'requested',1,'queued','2026-12-10 09:00:00','2026-12-10 09:00:00','2026-12-10 09:00:00','2026-12-10 09:00:00','2026-12-10 09:00:00'),
('a/target','1111111111111111111111111111111111111111',10,1,'completed',3,'completed','2026-12-10 09:00:00','2026-12-10 09:00:00','2026-12-10 09:00:10','2026-12-10 09:00:10','2026-12-10 09:00:10'),
('a/target','1111111111111111111111111111111111111111',10,2,'completed',3,'completed','2026-12-10 09:00:00','2026-12-10 09:01:00','2026-12-10 09:01:10','2026-12-10 09:01:10','2026-12-10 09:01:10')`
	if err := admin.Exec(t.Context(), runs); err != nil {
		t.Fatal(err)
	}
	const query = "SELECT run_attempt, status FROM events.issue_ci_runs(project = 'TL', issue_key = 'TL-120') ORDER BY run_attempt"
	if got, want := timelineRows(t, store, query), "1\tcompleted\n2\tcompleted"; got != want {
		t.Errorf("workflow attempts = %q, want %q", got, want)
	}
	const totals = "SELECT run_only_count, open_count FROM events.issue_ci_totals(project = 'TL', issue_key = 'TL-120')"
	if got, want := timelineRows(t, store, totals), "2\t0"; got != want {
		t.Errorf("workflow totals = %q, want %q", got, want)
	}
	// Two unknown attempts with distinct starts must survive an index-table merge.
	const unknownRuns = `INSERT INTO events.ci_runs (repository,head_sha,run_id,run_attempt,action,action_rank,status,created_at,run_started_at,updated_at,received_at,written_at) VALUES
('a/target','1111111111111111111111111111111111111111',20,0,'completed',3,'completed','2026-12-10 09:00:00','2026-12-10 09:02:00','2026-12-10 09:02:10','2026-12-10 09:02:10','2026-12-10 09:02:10'),
('a/target','1111111111111111111111111111111111111111',20,0,'completed',3,'completed','2026-12-10 09:00:00','2026-12-10 09:03:00','2026-12-10 09:03:10','2026-12-10 09:03:10','2026-12-10 09:03:10')`
	if err := admin.Exec(t.Context(), unknownRuns); err != nil {
		t.Fatal(err)
	}
	if err := admin.Exec(t.Context(), "OPTIMIZE TABLE events.ci_runs_by_head FINAL"); err != nil {
		t.Fatal(err)
	}
	const unknown = "SELECT formatDateTime(started_at, '%H:%i:%S') FROM events.issue_ci_runs(project = 'TL', issue_key = 'TL-120') WHERE run_id = 20 ORDER BY started_at"
	if got, want := timelineRows(t, store, unknown), "09:02:00\n09:03:00"; got != want {
		t.Errorf("distinct unknown attempts after merge = %q, want %q", got, want)
	}
	if got, want := timelineRows(t, store, totals), "4\t0"; got != want {
		t.Errorf("totals after distinct unknown attempts = %q, want %q", got, want)
	}
	// If two known attempts share a start, the unknown one cannot be assigned to either.
	const ambiguous = `INSERT INTO events.ci_runs (repository,head_sha,run_id,run_attempt,action,action_rank,status,created_at,run_started_at,updated_at,received_at,written_at) VALUES
('a/target','1111111111111111111111111111111111111111',30,0,'requested',1,'queued','2026-12-10 09:00:00','2026-12-10 09:04:00','2026-12-10 09:04:00','2026-12-10 09:04:00','2026-12-10 09:04:00'),
('a/target','1111111111111111111111111111111111111111',30,1,'completed',3,'completed','2026-12-10 09:00:00','2026-12-10 09:04:00','2026-12-10 09:04:10','2026-12-10 09:04:10','2026-12-10 09:04:10'),
('a/target','1111111111111111111111111111111111111111',30,2,'completed',3,'completed','2026-12-10 09:00:00','2026-12-10 09:04:00','2026-12-10 09:04:20','2026-12-10 09:04:20','2026-12-10 09:04:20')`
	if err := admin.Exec(t.Context(), ambiguous); err != nil {
		t.Fatal(err)
	}
	const ambiguousQuery = "SELECT count(), countIf(isNull(run_attempt)) FROM events.issue_ci_runs(project = 'TL', issue_key = 'TL-120') WHERE run_id = 30"
	if got, want := timelineRows(t, store, ambiguousQuery), "3\t1"; got != want {
		t.Errorf("ambiguous attempt assignment = %q, want %q", got, want)
	}
}

// Two absent attempt numbers do not identify a job's workflow attempt.
func issueCIWaitUnknownParentAttemptStaysUnknown(t *testing.T, store *telemetrytest.Store) {
	addCIAttemptFixture(t, store)
	const priorRuns = "SELECT count() FROM events.issue_ci_runs(project = 'TL', issue_key = 'TL-120')"
	if got := timelineRows(t, store, priorRuns); got != "0" {
		t.Fatalf("a credited head with no run deliveries has %s workflow attempts, want none", got)
	}
	admin := store.Client(telemetrytest.Admin)
	const runs = `INSERT INTO events.ci_runs (repository,head_sha,run_id,run_attempt,action,action_rank,status,created_at,run_started_at,updated_at,received_at,written_at)
SELECT 'a/target','1111111111111111111111111111111111111111',run_id,attempt,'completed',3,'completed',
    now64(3)-INTERVAL 600 SECOND,now64(3)-INTERVAL 600 SECOND,now64(3)-INTERVAL 300 SECOND,now64(3)-INTERVAL 300 SECOND,now64(3)
FROM values('run_id UInt64, attempt UInt32',(10,0),(11,1),(12,1))`
	const jobs = `INSERT INTO events.ci_jobs (repository,head_sha,job_id,run_id,run_attempt,action,action_rank,status,created_at,started_at,received_at,written_at)
SELECT 'a/target','1111111111111111111111111111111111111111',job_id,run_id,attempt,'in_progress',3,'in_progress',
    now64(3)-INTERVAL 180 SECOND,now64(3)-INTERVAL 120 SECOND,now64(3),now64(3)
FROM values('job_id UInt64, run_id UInt64, attempt UInt32',(1,10,0),(2,11,1),(3,12,2))`
	for _, statement := range []string{runs, jobs} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	const query = "SELECT job_id, open_state FROM events.issue_ci_jobs(project = 'TL', issue_key = 'TL-120') ORDER BY job_id"
	if got, want := timelineRows(t, store, query), "1\tunknown\n2\tend_missing\n3\tunknown"; got != want {
		t.Errorf("open parent states = %q, want %q", got, want)
	}
}

// A marker that names no head changes an issue's stored CI as it changes the live views, which
// apply a marker by its repository and object id: PUB-1's pull request acme/widgets#1 has two open
// jobs on its head, 991 of run 99 and 993 of run 98. A headless workflow_job marker of 991's
// completion marks PUB-1 changed, and after a CI refresh its stored CI counts 991 end_missing, as
// the live view does; then a headless workflow_run marker of run 98's completion marks it again,
// and the stored CI counts 993 end_missing too. The review of #12679 found no mark for either, so
// the stored CI kept counting them unknown.
func TestAHeadlessCIMarkerMarksTheIssuesOfItsJobOrRun(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PUB", EventID: 100, Visibility: model.ProjectPublic, Repositories: []string{"acme/widgets"}}}); err != nil {
		t.Fatal(err)
	}
	admin := store.Client(telemetrytest.Admin)
	exec := func(statement string) {
		t.Helper()
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`INSERT INTO events.pull_request_credit_events (project, event_id, issued_at, repo, number, to_issue, written_at) VALUES
('PUB', 10, '2026-12-20 09:00:00', 'acme/widgets', 1, 'PUB-1', now64(3))`)
	exec(`INSERT INTO events.pull_request_head_events (repository, number, fact_key, head_sha, received_at) VALUES
('acme/widgets', 1, 'pr1', 'head-marker', '2026-12-20 09:00:00')`)
	exec(`INSERT INTO events.ci_jobs_by_head (repository, head_sha, job_id, run_id, run_attempt, action_rank, status, name, runner_name, created_at, started_at, received_at)
SELECT 'acme/widgets', 'head-marker', job, run, 1, 3, 'in_progress', 'unit', 'runner', now64(3) - INTERVAL 120 SECOND, now64(3) - INTERVAL 110 SECOND, now64(3) - INTERVAL 30 SECOND
FROM (SELECT arrayJoin([(991, 99), (993, 98)]) AS x, x.1 AS job, x.2 AS run)`)
	settleCI(t, store)

	marks := func() int {
		t.Helper()
		return count(t, store, "SELECT count() FROM events.timeline_changes WHERE project = 'PUB' AND issue_key = 'PUB-1'")
	}
	const live = "SELECT open_count, end_missing_count, unknown_open_count FROM events.issue_ci_waits(project = 'PUB', issue_key = 'PUB-1')"
	const stored = "SELECT open_count, end_missing_count, unknown_open_count FROM events.issue_ci_waits_public WHERE project = 'PUB' AND issue_key = 'PUB-1'"
	if got, want := store.Query(t, telemetrytest.Reader, stored), "2\t0\t2"; got != want {
		t.Fatalf("PUB-1's stored CI before any marker: got %q, want %q", got, want)
	}
	for _, marker := range []struct{ what, event, object, want string }{
		{"a headless workflow_job marker of job 991's completion", "workflow_job", "991", "2\t1\t1"},
		{"a headless workflow_run marker of run 98's completion", "workflow_run", "98", "2\t2\t0"},
	} {
		settleCI(t, store)
		before := marks()
		exec(`INSERT INTO events.ci_markers (repository, delivery_id, event, object_id, action, head_sha, body_bytes, reason, received_at, written_at) VALUES
('acme/widgets', 'headless-` + marker.object + `', '` + marker.event + `', ` + marker.object + `, 'completed', '', 1, 'oversize', now64(3), now64(3))`)
		if after := marks(); after <= before {
			t.Errorf("%s marks PUB-1 changed %d times, want more than the %d before it", marker.what, after, before)
		}
		refreshCI(t, store)
		if got := timelineRows(t, store, live); got != marker.want {
			t.Fatalf("control: the live CI of PUB-1 after %s: got %q, want %q", marker.what, got, marker.want)
		}
		if got := store.Query(t, telemetrytest.Reader, stored); got != marker.want {
			t.Errorf("PUB-1's stored CI after %s and a CI refresh: got %q, want %q, as the live view gives", marker.what, got, marker.want)
		}
	}
}
