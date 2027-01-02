package telemetry_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func githubCIReceiptsStayOutOfDeliveryAndCIFacts(t *testing.T, store *telemetrytest.Store) {
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PRIVATE", Visibility: model.ProjectPrivate, EventID: 2, Repositories: []string{"acme/private"}},
		{Project: "PUBLIC", Visibility: model.ProjectPublic, EventID: 1, Repositories: []string{"acme/public"}},
	}); err != nil {
		t.Fatal(err)
	}
	var rows strings.Builder
	insert := func(item contracts.Envelope) {
		t.Helper()
		body, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		row, err := json.Marshal(map[string]string{"stream": "ENVOY_NOTIFICATIONS", "subject": item.Topic, "body": string(body)})
		if err != nil {
			t.Fatal(err)
		}
		rows.Write(row)
		rows.WriteByte('\n')
	}
	for _, name := range []string{"private", "public"} {
		input := contracts.GithubEnvelopeInput{
			Event: "check_run", Delivery: name + "-receipt", EventID: name + "-receipt",
			Body: map[string]any{
				"action":     "completed",
				"repository": map[string]any{"full_name": "Acme/" + name, "id": float64(42)},
				"check_run":  map[string]any{"id": float64(7), "head_sha": "abcdef1234567890abcdef1234567890abcdef12"},
			},
		}
		receipt, err := contracts.GitHubCIReceiptFor(input, 90)
		if err != nil {
			t.Fatal(err)
		}
		insert(receipt)
		if name == "public" {
			// A source regression would send the receipt through the same classifier as a delivery.
			control := receipt
			control.Source = "github"
			control.EventID = "github-source-control"
			insert(control)
			input.Body["repository"] = map[string]any{"id": float64(43)}
			if _, err := contracts.GitHubCIReceiptFor(input, 91); err == nil {
				t.Fatal("producer accepted receipt for an unnamed repository")
			}
			receipt.Topic = "notifications.github.unknown.unknown.ci.receipt"
			receipt.EventID = "unnamed-receipt"
			receipt.Payload = `{"repository":{},"kind":"check_run"}`
			insert(receipt)
		}
	}
	if err := store.Client(telemetrytest.Connect).Exec(t.Context(),
		"INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+rows.String()); err != nil {
		t.Fatal(err)
	}
	if got := count(t, store, "SELECT count() FROM events.bus WHERE endsWith(subject, '.ci.receipt')"); got != 4 {
		t.Fatalf("bus stores %d of the four ingested envelopes", got)
	}
	if got := store.Query(t, telemetrytest.Admin, `SELECT JSONExtractString(JSONExtractString(body, 'payload'), 'repository', 'full_name')
FROM events.bus WHERE JSONExtractString(body, 'event_id') = 'private-receipt'`); got != "Acme/private" {
		t.Fatalf("raw bus lost the private receipt's repository: %q", got)
	}
	if got := store.Query(t, telemetrytest.Admin, "SELECT event_id FROM events.github_deliveries"); got != "github-source-control" {
		t.Fatalf("GitHub deliveries: %q, want the deliberately mis-sourced control only", got)
	}
	if got := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.github_deliveries_public WHERE event_id LIKE '%-receipt'"); got != "0" {
		t.Fatalf("public GitHub deliveries contain %s receipts", got)
	}
	for _, table := range []string{"ci_jobs", "ci_runs", "ci_markers"} {
		if got := count(t, store, "SELECT count() FROM events."+table); got != 0 {
			t.Fatalf("events.%s materialized %d receipts", table, got)
		}
	}
}

// The runner records when it applied each version: every version a run applies holds an applied_at
// from the run, never the epoch a column with no default reads (1970-01-01), which is what a
// version table made with no default held. The target's store holds the versions older than its
// cutoff (clickhouse_before_authoritative_read_objects), which Bazel applied with the same
// runner, so the run applies the rest: the table then holds one row for each version the run
// applied, and the version and applied_at of each version the store held as they were before the
// run.
func TestTheRunnerRecordsWhenItAppliedEachVersion(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	const rows = "SELECT version, applied_at FROM events.legion_schema_versions FINAL"
	held := ""
	if count(t, store, "SELECT count() FROM system.tables WHERE database = 'events' AND name = 'legion_schema_versions'") == 1 {
		held = store.Query(t, telemetrytest.Admin, rows+" ORDER BY version")
	}
	began := store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC')")
	applied := store.Migrate(t)
	if len(applied) == 0 {
		t.Fatal("the run applied no version, so there is no applied_at to read")
	}
	versions := make([]string, len(applied))
	for index, version := range applied {
		versions[index] = strconv.Itoa(version)
	}
	list := strings.Join(versions, ", ")
	ran := "SELECT %s FROM events.legion_schema_versions FINAL WHERE version IN (" + list + ")"
	if recorded := count(t, store, fmt.Sprintf(ran, "count()")); recorded != len(applied) {
		t.Fatalf("events.legion_schema_versions holds %d of the %d versions the run applied", recorded, len(applied))
	}
	if kept := store.Query(t, telemetrytest.Admin, rows+" WHERE version NOT IN ("+list+") ORDER BY version"); kept != held {
		t.Fatalf("the run changed the rows of the versions the store held before it:\nbefore:\n%s\nafter:\n%s", held, kept)
	}
	before := store.Query(t, telemetrytest.Admin, fmt.Sprintf(ran, "min(applied_at)"))
	if early := count(t, store, fmt.Sprintf(ran, "count()")+" AND applied_at < toDateTime64('"+began+"', 3, 'UTC')"); early != 0 {
		t.Errorf("%d of the %d versions the run applied record an applied_at before the run began at %s (the earliest is %s): applied_at takes no time from the insert", early, len(applied), began, before)
	}
}

// ciReadDeadline bounds the wait for the reader to read a CI stream that appeared after it started.
// The reader's CI input fails its connect while the durable clickhouse-ci does not exist, and tries
// again at a pause that doubles from 100 ms to at most 1 s (reader/redpanda-connect.yaml's header:
// benthos v4.86.0 internal/component/input/async_reader.go lines 50-53), so 30 s is a reader that
// does not try again. The steps before this wait take a few seconds (the wait for two failed
// connects ends at the second one, which the pauses above put under a second after the reader
// starts), so that failure, with the reader's log, comes before the case's 60 s limit.
const ciReadDeadline = 30 * time.Second

// readerConnectFailure is the line Redpanda Connect logs at each failed connect of an input
// (async_reader.go line 139).
const readerConnectFailure = "Failed to connect to"

// ciConnectFailures counts the reader's failed connects of its CI input in log: each line of the
// failure that names the input's label or its durable.
func ciConnectFailures(log string) int {
	failures := 0
	for line := range strings.Lines(log) {
		if strings.Contains(line, readerConnectFailure) && (strings.Contains(line, "clickhouse_ci") || strings.Contains(line, "clickhouse-ci")) {
			failures++
		}
	}
	return failures
}

// Until a deployment switches its CI lane on, its NATS has no ENVOY_CI_EVENTS stream and no
// clickhouse-ci durable, and Dispatch applies the migrations at boot all the same. On such a NATS
// every migration the store lacks applies (the target's store holds those older than its cutoff,
// which Bazel applied with no NATS running), the reader runs and stores the notification lane's
// rows, and its log shows its CI input's connect failing, again and again; once the stream and the
// durable appear, the reader reads the CI lane with no restart, and its CI input fails no more.
// ClickHouse, which reads no NATS, counts no NATS error. Controls: the CI case's rows are none
// before the stream exists, so the check reads rows the new stream brought; and a query the test
// makes fail shows in system.errors, so the read of it sees errors.
func TestTheMigrationsApplyBeforeTheCIStreamExists(t *testing.T) {
	options := telemetrytest.EnvOptions()
	options.WithoutCI = true
	store := sharedStore.Start(t, options)
	const throwCount = "SELECT sum(value) FROM system.errors WHERE name = 'FUNCTION_THROW_IF_VALUE_IS_NON_ZERO'"
	const natsErrors = "SELECT groupArray(name || ' ' || toString(value)) FROM (SELECT name, value FROM system.errors WHERE name ILIKE '%NATS%' AND value > 0 ORDER BY name)"
	natsBefore := store.Query(t, telemetrytest.Admin, natsErrors)
	if applied := store.Migrate(t); len(applied) == 0 {
		t.Fatal("the run applied no version on a store with no CI stream")
	}
	store.GrantReaders(t)
	notifications, err := telemetrytest.LoadCase(filepath.Join("testdata", "one-record", "daemon-state"))
	if err != nil {
		t.Fatal(err)
	}
	notifications.PublishOnce(t, store, telemetrytest.Direct)
	store.Settle(t)
	notifications.Check(t, store)
	jobs, err := telemetrytest.LoadCase(filepath.Join("testdata", "one-record", "ci-job"))
	if err != nil {
		t.Fatal(err)
	}
	const ciRows = "SELECT count() FROM events.ci_jobs FINAL WHERE repository = 'acme/gadgets'"
	if before := count(t, store, ciRows); before != 0 {
		t.Fatalf("control: events.ci_jobs holds %d of the CI case's rows before its stream exists", before)
	}
	store.StopReader(t)
	store.StartShippedReader(t)
	// The input tries again at least once a second, so 30 s is a reader that logs no failed connect.
	waited := time.Now()
	absent := testwait.Until(t, "two failed connects of the reader's CI input while the CI stream is absent", func() (int, bool) {
		failed := ciConnectFailures(store.ReaderLog(t))
		if failed < 2 && time.Since(waited) > 30*time.Second {
			t.Fatalf("the reader logged %d failed connects of its CI input in 30 s while the CI stream was absent, want two or more\nits log:\n%s", failed, store.ReaderLog(t))
		}
		return failed, failed >= 2
	})
	store.ProvisionCI(t)
	appeared := time.Now()
	jobs.PublishOnce(t, store, telemetrytest.Direct)
	testwait.Until(t, fmt.Sprintf("the reader to read the CI stream within %s of its appearing", ciReadDeadline), func() (int, bool) {
		rows := count(t, store, ciRows)
		if rows == 0 && time.Since(appeared) > ciReadDeadline {
			t.Fatalf("the reader read no message within %s of the CI stream and durable appearing: it needs a restart to read them\nits log:\n%s", ciReadDeadline, store.ReaderLog(t))
		}
		return rows, rows > 0
	})
	read := time.Since(appeared)
	after := ciConnectFailures(store.ReaderLog(t))
	store.Settle(t)
	jobs.Check(t, store)
	for range 2 {
		store.AwaitCIPullAfter(t, time.Now())
	}
	log := store.ReaderLog(t)
	if later := ciConnectFailures(log); later != after {
		t.Errorf("the reader's CI input failed %d more connects after it read the stream, in which it asked its durable for a message twice more, want none", later-after)
	}
	for line := range strings.Lines(log) {
		if strings.Contains(line, readerConnectFailure) && strings.Contains(line, "clickhouse_ci") {
			t.Logf("a failed connect of the CI input, as the reader logs it: %s", strings.TrimSpace(line))
			break
		}
	}
	t.Logf("the reader logged %d failed connects of its CI input while the stream was absent and %d in all, and read the CI stream %s after it appeared, with no restart", absent, after, read.Round(time.Millisecond))
	admin := store.Client(telemetrytest.Admin)
	before := count(t, store, throwCount)
	if _, err := admin.Query(t.Context(), "SELECT throwIf(1, 'the control of system.errors')"); err == nil {
		t.Fatal("control: a throwIf(1) answered")
	}
	if after := count(t, store, throwCount); after <= before {
		t.Fatalf("control: the throwIf count changed from %d to %d, want an increase", before, after)
	}
	if after := store.Query(t, telemetrytest.Admin, natsErrors); after != natsBefore {
		t.Errorf("ClickHouse's NATS errors changed from %s to %s, and it reads no NATS", natsBefore, after)
	}
}

// Two runners that start at once each apply a version once between them while they hold the key:
// the server finished one insert into events.legion_schema_versions for each version
// (system.query_log). The count is of inserts, not of rows, since a Replicated table keeps one of
// two inserts identical byte for byte and a merge keeps one row of two for a version. So the test
// ends with two identical inserts of one version, which must count as two and leave one row: a count
// of rows would miss a version applied twice. The target's store holds the versions older than its
// cutoff, so the runners race over the newer ones, at least two, so that a runner that holds the key
// for its first version only and applies the next without it shows too.
//
// The tests of the migration runner start from clickhouse_before_authoritative_read_objects, one test
// to a target, and apply the migrations that its store lacks: 20270102000552_authoritative_read_objects
// and each one after it. Each new migration adds its own time to theirs: when they apply more than
// about five, move their cutoff forward, and leave at least two to apply, so that the two runners race
// over more than one version and the runner that loses its key after its first version leaves at least
// one to the other.
func TestTwoRunnersApplyEachVersionOnceUnderTheKey(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	since := store.Query(t, telemetrytest.Admin, "SELECT now64(6)")
	versions := runTwo(t, store.Client(telemetrytest.Schema))
	if versions < 2 {
		t.Fatalf("the two runners applied %d versions, want two or more, so that a key held for one version alone shows: give the target a store with an earlier cutoff", versions)
	}
	if inserts := versionInserts(t, store, since); inserts != versions {
		t.Errorf("two runners under the key made %d inserts of a version for %d versions, want one each", inserts, versions)
	}
	again := store.Query(t, telemetrytest.Admin, "SELECT now64(6)")
	for range 2 {
		if err := store.Client(telemetrytest.Schema).Exec(t.Context(), "INSERT INTO events.legion_schema_versions (version, name, checksum, applied_checksum, applied_at) VALUES (1, 'twice', '', '', '"+again+"')"); err != nil {
			t.Fatal(err)
		}
	}
	inserts, rows := versionInserts(t, store, again), count(t, store, "SELECT count() FROM events.legion_schema_versions WHERE version = 1")
	if inserts != 2 || rows != 1 {
		t.Errorf("two identical inserts of one version count as %d inserts and leave %d rows, want two inserts and one row", inserts, rows)
	}
}

// A runner asks its key's session before each statement and sends none once it finds that the
// session ended after its first version: the two insert each version once between them. The
// target's store holds the versions older than its cutoff, so the session ends at the first row
// the run adds to events.legion_schema_versions (on an empty store, its first row), and the later
// runner applies the rest: the losing runner applies exactly one version while at least one remains.
//
//nolint:paralleltest // it takes the one shared event store, whose tests must run serially.
func TestARunnerThatLostItsKeySendsNoFurtherStatement(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	client := store.Client(telemetrytest.Schema)
	since := store.Query(t, telemetrytest.Admin, "SELECT now64(6)")
	const versionRows = "SELECT sum(total_rows) FROM system.tables WHERE database = 'events' AND name = 'legion_schema_versions'"
	start := store.Query(t, telemetrytest.Admin, versionRows)
	var later []int
	losing := func(ctx context.Context, fn func(context.Context, func(context.Context) error) error) error {
		return fn(ctx, func(ctx context.Context) error {
			if store.Query(t, telemetrytest.Admin, versionRows) == start {
				return nil
			}
			if later == nil {
				var err error
				if later, err = telemetry.Migrate(ctx, client, telemetrytest.Unlocked); err != nil {
					return err
				}
			}
			return errors.New("the test's session ended")
		})
	}
	applied, err := telemetry.Migrate(t.Context(), client, losing)
	if err == nil || !strings.Contains(err.Error(), "the test's session ended") || len(applied) != 1 || len(later) == 0 {
		t.Fatalf("the runner that lost its key applied %v and answered %v, and the later one applied %v; want one version and an error that says the session ended, and then every other version", applied, err, later)
	}
	if inserts, versions := versionInserts(t, store, since), 1+len(later); inserts != versions {
		t.Errorf("the two runners made %d inserts of a version for %d versions, want one each", inserts, versions)
	}
}

// versionInserts is how many inserts into events.legion_schema_versions the store's server
// finished from since on, after it writes its query log out.
func versionInserts(t *testing.T, store *telemetrytest.Store, since string) int {
	t.Helper()
	store.FlushLogs(t)
	return count(t, store, "SELECT count() FROM system.query_log WHERE type = 'QueryFinish' AND query_kind = 'Insert' AND has(tables, 'events.legion_schema_versions') AND event_time_microseconds >= toDateTime64('"+since+"', 6)")
}

// runTwo runs two runners at once, each under the one key, and answers how many versions the set
// holds, failing t on either runner's error.
func runTwo(t *testing.T, client *eventstoreaccess.Client) int {
	t.Helper()
	var key sync.Mutex
	held := func(ctx context.Context, fn func(context.Context, func(context.Context) error) error) error {
		key.Lock()
		defer key.Unlock()
		return telemetrytest.Unlocked(ctx, fn)
	}
	var wait sync.WaitGroup
	results := make([][]int, 2)
	errs := make([]error, 2)
	for runner := range 2 {
		wait.Go(func() {
			results[runner], errs[runner] = telemetry.Migrate(t.Context(), client, held)
		})
	}
	wait.Wait()
	for runner, err := range errs {
		if err != nil {
			t.Fatalf("runner %d: %v", runner, err)
		}
	}
	return max(len(results[0]), len(results[1]))
}

// readerWithheld are the tables legion_reader may not read: the raw rows, which hold every
// project's; every typed table but the version table, which it reads only through the views that
// leave a private project's rows out (laneViews, repositoryViews, dispatch_events_public,
// dispatch_records_public, bus_freshness, and the GitHub use views github_use_hourly,
// github_refused_hourly, github_quota and github_holds); each project's visibility; the sets of
// public projects and private repositories those views read; githubUseEngine, which it reads
// through github_use_hourly and github_refused_hourly; the deployment's repository list,
// code_repositories, which can name private projects and repositories and has no view; the
// timeline's tables and views, each view of which it reads through its public view, and each
// issue's visit list (stage_visit_lists), which stage_visits and issue_intervals read and which it
// reads through stage_visits_public; the views of the versions, prompts and blockers migration, of
// the acceptance and edges migration and of the project deploys migration, each of which it reads
// through its public view; the prerequisite edges migration's records and waits, which it reads
// only as edges through issue_blocked_by_edges_public; the step and repository CI views, each of
// which it reads through its public view, and their inputs; the review rounds' table and view, the
// view of which it reads through its public view; Dispatch's views (dispatchReadViews), each
// read through its public view too; the views of one snapshot of a stored table
// (oneSnapshotViews), which legion_dispatch_reader reads; the delivery ledger's tables and
// views (deliveryLedgerObjects), which name every repository's runs and no project, and whose
// readers' views their own logins will read; and the views the delivery ledger's object fields
// migration makes anew (ledgerObjectsViews), which name every repository's runs too.
// events.github_rate's malformed count, events.github_rate_malformed, names no project, and
// legion_reader reads it.
var readerWithheld = slices.Concat([]string{"bus", "bus_in", "dispatch_events", "dispatch_events_history", "dispatch_records", "project_visibility", "project_visibility_ranked", "public_projects",
	"private_repositories", "legion_state_events", "legion_worker_events", "github_deliveries", "envoy_delivery_ends",
	"ci_jobs", "ci_runs", "ci_markers", "github_rate", "github_rate_hour_cells", "github_rate_stream_hours", "github_rate_stream_days",
	"github_rate_hour_callers", "github_rate_listed_callers", "github_rate_holds", "github_rate_readings", githubUseEngine, "code_repositories",
	"issue_facts", "check_results", "pull_request_credit_events", "pull_request_credits", "project_default_assignees",
	"pull_request_facts", "pull_request_deliveries", "timeline_changes", "issue_timeline_rows", "stage_visit_lists", "issue_root_paths", "tree_fact_rows",
	"state_unknown_intervals", "pull_request_head_events", "ci_jobs_by_head", "ci_runs_by_head", "issue_ci_run_attempts", "issue_ci_summary",
	"ci_run_requests", "ci_job_steps", "repository_ci_heads", "repository_ci_double_runs", "repository_ci_queue_moves", "pull_request_reviews"}, timelineViews,
	versionsBlockersViews, acceptanceEdgesViews, projectDeploysViews, prerequisiteEdgesObjects, repositoryCIViews, reviewRoundsViews, dispatchReadViews, storedCIObjects,
	storedBlockerObjects, oneSnapshotViews, deliveryLedgerObjects, ledgerObjectsViews)

var storedCIObjects = []string{"issue_ci_rows", "pull_request_heads_of", "issue_ci_run_attempts_of", "issue_ci_jobs_of", "issue_ci_runs_of",
	"issue_ci_summary_of", "issue_design_gate_holds_of", "stored_visit_segments", "visit_segment_rows", "pull_request_heads_part_of",
	"issue_ci_run_attempts_part_of", "issue_ci_jobs_part_of", "issue_ci_runs_part_of", "issue_ci_observations_part_of", "issue_ci_part_sums_of",
	"issue_ci_parts", "issue_ci_parts_done", "issue_ci_parts_state", "issue_ci_part_inputs_of", "issue_ci_published_of", "issue_ci_part_rows_of",
	"issue_ci_rows_of"}

var storedBlockerObjects = []string{"issue_blocker_waits_rules", "issue_blocked_by_edges_rules", "issue_blocker_wait_rows", "issue_blocked_by_edge_rows"}

var oneSnapshotViews = []string{"issue_root_paths_of_snapshot", "first_starts_of_snapshot", "first_starts_public_of_snapshot",
	"issue_blocker_waits_of_snapshot", "issue_blocked_by_edges_of_snapshot", "issue_blocked_by_edges_public_of_snapshot"}

// timelineViews are the views of the timeline migration, 20261222030000_issue_timeline, of the
// tree migration, 20261222030200_tree_facts, the visit versions of
// 20261222063453_stage_visit_versions, the CI views of 20261222150033_issue_ci_wait and the visit
// segments of 20261222163556_stage_visit_segments; each has a public view, <name>_public, that
// legion_reader reads.
var timelineViews = []string{"issue_lives", "issue_state_spans", "issue_pull_requests", "person_waits", "stage_visits",
	"issue_intervals", "issue_timeline", "issue_events", "issues_finished", "stage_stats", "issue_type_summaries", "issue_roots", "first_starts",
	"stage_visit_versions", "pull_request_heads", "issue_ci_jobs", "issue_ci_runs", "issue_ci_waits", "issue_ci_totals",
	"stage_visit_segments"}

// versionsBlockersViews are the views of the versions, prompts and blockers migration,
// 20261222063651_versions_prompts_blockers; each has a public view, <name>_public, that
// legion_reader reads.
var versionsBlockersViews = []string{"document_versions", "document_versions_by_issue", "prompts", "prompts_by_session",
	"session_releases", "release_windows", "issue_blocker_waits", "issue_blocker_waits_summary"}

// acceptanceEdgesViews are the views of the acceptance and edges migration,
// 20261222070702_acceptance_edges; each has a public view, <name>_public, that legion_reader reads.
var acceptanceEdgesViews = []string{"issue_check_results", "issue_deploys", "issue_blocked_by_edges"}

// projectDeploysViews are the views of the project deploys migration, 20261222073103_project_deploys;
// each has a public view, <name>_public, that legion_reader reads.
var projectDeploysViews = []string{"project_deploys"}

// prerequisiteEdgesObjects are the table and view of the prerequisite edges migration,
// 20261222075634_prerequisite_edges, that legion_reader does not read: they name repositories and
// pull requests of projects not marked public.
var prerequisiteEdgesObjects = []string{"pull_request_prerequisite_records", "pull_request_prerequisites"}

// repositoryCIViews are the repository CI views of 20261222110830_repository_ci; each has a public
// view, <name>_public, that legion_reader reads.
var repositoryCIViews = []string{"repository_ci_runs", "repository_ci_jobs", "repository_ci_job_times", "repository_ci_queue_times",
	"repository_ci_queue_removals", "repository_ci_rework", "repository_ci_rework_summary", "repository_ci_runner_minutes",
	"repository_ci_merges", "repository_ci_waits", "repository_ci_wait_summary", "repository_ci_wait_parts",
	"repository_ci_wait_part_ranks", "repository_ci_r5_counts", "repository_ci_ceilings", "repository_ci_completeness"}

// reviewRoundsViews are the views of the review rounds' migration, 20261222150032_review_rounds;
// each has a public view, <name>_public, that legion_reader reads.
var reviewRoundsViews = []string{"review_rounds"}

// dispatchReadViews are the views of the numbers Dispatch shows, 20261222150030_dispatch_reads;
// each has a public view, <name>_public, that legion_reader reads.
var dispatchReadViews = []string{"issue_segment_figures", "issue_stage_figures", "project_ci_runs", "project_ci_jobs", "project_lead_times"}

// The types of the plans the CI refreshes pass their rows views (events.issue_ci_part_rows_of and
// events.issue_ci_rows_of).
const (
	ciPartsPlanType = "Tuple(Array(Tuple(String, String)), UInt64, Tuple(Array(UInt64), Array(UInt64), Array(Tuple(UInt64, UInt64, UInt64, UInt64, UInt64, UInt64, UInt64, UInt64))), Array(UInt64), Tuple(DateTime64(3, 'UTC'), String, String))"
	ciRowsPlanType  = "Tuple(Array(Tuple(String, String, UInt64, DateTime64(3, 'UTC'))), Array(Tuple(String, String)), Array(Tuple(String, String)), Tuple(DateTime64(3, 'UTC'), String, String))"
)

// sampleValues stand for a parameterized view's parameter, by its type: a read of the view with
// them reads no issue, as no project is named NONE, no repository, as none is named NONE-%, and no
// snapshot, as none has the id NONE.
var sampleValues = map[string]string{"String": "'NONE-%'", "DateTime64(3, 'UTC')": "'2026-01-01 00:00:00'",
	"DateTime64(9, 'UTC')": "'2026-01-01 00:00:00'", "DateTime('UTC')": "'2026-01-01 00:00:00'", "Array(String)": "['ci-ok']",
	"Array(Tuple(String, String))": "[('NONE', 'NONE-%')]", "Tuple(DateTime64(3, 'UTC'), String)": "('2026-01-01 00:00:00', 'NONE')",
	"UInt64": "1", "Array(UInt64)": "[1]", "Array(Tuple(String, String, UInt64))": "[('NONE', 'NONE-%', 1)]",
	ciPartsPlanType: "([('NONE', 'NONE-%')], 1, ([0], [0], [(0, 0, 0, 0, 0, 0, 0, 0)]), [0], ('2026-01-01 00:00:00', 'NONE', 'NONE-%'))",
	ciRowsPlanType:  "([('NONE', 'NONE-%', 1, '2026-01-01 00:00:00')], [('NONE', 'NONE-%')], [('NONE', 'NONE-%')], ('2026-01-01 00:00:00', 'NONE', 'NONE-%'))"}

// viewParameter is a parameter of a parameterized view of the store, as system.tables lists it
// (parameterized_view_parameters): the view, the parameter's name and its type.
type viewParameter struct{ view, name, kind string }

// viewParameters lists the parameters of the store's parameterized views, the views by name and
// each view's parameters in the order system.tables gives them.
func viewParameters(t *testing.T, store *telemetrytest.Store) []viewParameter {
	t.Helper()
	answer := store.Query(t, telemetrytest.Admin, "SELECT name, p.1, p.2 FROM system.tables ARRAY JOIN parameterized_view_parameters AS p WHERE database = 'events' ORDER BY name")
	unescape := strings.NewReplacer(`\\`, `\`, `\'`, `'`)
	var parameters []viewParameter
	for line := range strings.Lines(answer) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(fields) != 3 {
			continue
		}
		parameters = append(parameters, viewParameter{fields[0], fields[1], unescape.Replace(fields[2])})
	}
	return parameters
}

// sampleArguments gives each parameterized view of the store the argument list a read of it takes,
// with a sample value (sampleValues) for each parameter system.tables lists for it
// (viewParameters); a table that takes none is not in the map. A view with a parameter of a type
// no sample stands for is a problem, and is not in the map, so a test that reads every table
// reports it rather than leave it unread.
func sampleArguments(t *testing.T, store *telemetrytest.Store) (map[string]string, []string) {
	t.Helper()
	parameters, unread := map[string][]string{}, map[string]bool{}
	var problems []string
	for _, parameter := range viewParameters(t, store) {
		value, ok := sampleValues[parameter.kind]
		if !ok {
			problems = append(problems, fmt.Sprintf("events.%s takes %s of type %s, for which no sample value stands, so no test reads it", parameter.view, parameter.name, parameter.kind))
			unread[parameter.view] = true
			continue
		}
		parameters[parameter.view] = append(parameters[parameter.view], parameter.name+" = "+value)
	}
	arguments := map[string]string{}
	for view, list := range parameters {
		if !unread[view] {
			arguments[view] = "(" + strings.Join(list, ", ") + ")"
		}
	}
	return arguments, problems
}

// The reader roles' grants and limits. legion_dispatch_reader reads every table and view of the
// migrations, a parameterized view with a sample value for each parameter (sampleArguments);
// legion_reader reads each but readerWithheld, the views among them, and is refused each of
// readerWithheld (ACCESS_DENIED), each refusal's control being legion_dispatch_reader's answer to
// the same query. A view with a parameter no sample stands for fails the test, so no view goes
// unread: the control is a view of the test's own with such a parameter. The migrations load no
// row of the repository list. legion_dispatch_reader reads under Dispatch's read limits, which a
// query can lower, cannot raise, and cannot take away by setting one to 0, which ClickHouse reads
// as no limit; a read past a limit fails, and no query of it runs on more than 2 threads. Each
// limit's control is the same query as ReaderPlans, a user of legion_reader that may set any setting,
// which runs under no such limit and answers it. Both roles carry the join setting
// (query_plan_join_swap_table = 0) and read with the query condition cache off
// (use_query_condition_cache = 0) with no setting on the query; their control is the admin login.
// The tables are read one at a time, in their order. For each table, legion_dispatch_reader's read
// comes before legion_reader's read or refusal. A read that fails is reported, and the other reads
// still run.
func TestTheReaderRolesReadTheStoreUnderTheirLimits(t *testing.T) {
	store := migratedStore(t)
	tables := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT name FROM system.tables WHERE database = 'events' AND engine != 'MaterializedView' ORDER BY name"))
	made := slices.Concat([]string{"dispatch_events_public", "dispatch_records_public", "bus_freshness", "legion_schema_versions", "github_rate_malformed"},
		readerWithheld, slices.Collect(maps.Keys(telemetrytest.TypedTables)))
	for _, lane := range laneViews {
		made = append(made, lane.view)
	}
	made = append(made, repositoryViews...)
	made = append(made, "ci_job_steps_public")
	for _, view := range slices.Concat(timelineViews, versionsBlockersViews, acceptanceEdgesViews, projectDeploysViews, repositoryCIViews, reviewRoundsViews, dispatchReadViews) {
		made = append(made, view+"_public")
	}
	for _, want := range made {
		if !slices.Contains(tables, want) {
			t.Fatalf("the migrations made %v, which lacks events.%s", tables, want)
		}
	}
	arguments, problems := sampleArguments(t, store)
	for _, problem := range problems {
		t.Error(problem)
	}
	for _, table := range tables {
		read := "SELECT count() FROM events." + table + arguments[table]
		count, err := store.Client(telemetrytest.DispatchReader).Query(t.Context(), read+" FORMAT TabSeparated")
		if err != nil {
			t.Errorf("%s as %s: %v", read, telemetrytest.DispatchReader.User, err)
		} else if count = strings.TrimSuffix(count, "\n"); table == "code_repositories" && count != "0" {
			t.Errorf("the migration populated the repository list: %s rows", count)
		}
		if !slices.Contains(readerWithheld, table) {
			if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), read+" FORMAT TabSeparated"); err != nil {
				t.Errorf("%s as %s: %v", read, telemetrytest.Reader.User, err)
			}
			continue
		}
		if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), read); !eventstoreaccess.IsCode(err, accessDenied) {
			t.Errorf("legion_reader reading events.%s = %v, want ACCESS_DENIED", table, err)
		}
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "CREATE VIEW events.limits_control AS SELECT {n:UInt8} AS n"); err != nil {
		t.Fatalf("control: make a view of a parameter no sample stands for: %v", err)
	}
	if _, problems := sampleArguments(t, store); !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, "events.limits_control") }) {
		t.Errorf("control: a view of a UInt8 parameter is no problem of the reads (%q), so the test would leave it unread", problems)
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "DROP VIEW events.limits_control"); err != nil {
		t.Fatalf("control: drop events.limits_control: %v", err)
	}
	settings := "SELECT getSetting('max_execution_time'), getSetting('max_threads'), getSetting('max_memory_usage'), getSetting('max_bytes_to_read'), getSetting('max_result_rows'), getSetting('read_overflow_mode'), getSetting('result_overflow_mode'), getSetting('timeout_overflow_mode')"
	if got, want := store.Query(t, telemetrytest.DispatchReader, settings), "5\t2\t2000000000\t200000000\t100000\tthrow\tthrow\tthrow"; got != want {
		t.Errorf("legion_dispatch_reader's limits are %q, want %q", got, want)
	}
	// Both roles keep each join's right side as a view writes it (the timeline migration's ALTER
	// ROLE) and read with the query condition cache off (the reader query condition cache
	// migration's), from the role, with no setting on the query, and both migrations
	// kept the limits above. The control is the admin login, which holds neither role and reads
	// ClickHouse's defaults.
	const roleSettings = "SELECT getSetting('query_plan_join_swap_table'), getSetting('use_query_condition_cache')"
	for _, login := range []eventstoreaccess.Login{telemetrytest.DispatchReader, telemetrytest.Reader} {
		if got := store.Query(t, login, roleSettings); got != "false\tfalse" {
			t.Errorf("%s reads with query_plan_join_swap_table and use_query_condition_cache %q, want false and false from its role", login.User, got)
		}
	}
	if got := store.Query(t, telemetrytest.Admin, roleSettings); got != "auto\ttrue" {
		t.Errorf("control: the admin login, of no reader role, reads with query_plan_join_swap_table and use_query_condition_cache %q, want ClickHouse's defaults auto and true", got)
	}
	for _, row := range []struct {
		what, query string
		code        int
	}{
		{"an answer past 100,000 rows", "SELECT number FROM numbers(100001) FORMAT Null", tooManyRows},
		{"a read past 200 MB", "SELECT sum(number) FROM numbers(40000000)", tooManyBytes},
		{"a raised row limit", "SELECT 1 SETTINGS max_result_rows = 200000", constraintViolation},
		// ClickHouse reads 0 as no limit, and 0 is under every maximum, so a limit written MAX
		// alone is one a query takes away with 0. Each of the four is written MIN 1 MAX <n>.
		{"a query that turns off its time limit", "SELECT 1 SETTINGS max_execution_time = 0", constraintViolation},
		{"a query that turns off its memory limit", "SELECT 1 SETTINGS max_memory_usage = 0", constraintViolation},
		{"a query that turns off its read limit", "SELECT sum(number) FROM numbers(40000000) SETTINGS max_bytes_to_read = 0", constraintViolation},
		{"a query that turns off its row limit", "SELECT number FROM numbers(100001) SETTINGS max_result_rows = 0 FORMAT Null", constraintViolation},
		{"a raised thread count", "SELECT 1 SETTINGS max_threads = 3", constraintViolation},
	} {
		if _, err := store.Client(telemetrytest.DispatchReader).Query(t.Context(), row.query); !eventstoreaccess.IsCode(err, row.code) {
			t.Errorf("legion_dispatch_reader: %s = %v, want exception %d", row.what, err, row.code)
		}
		if _, err := store.Client(telemetrytest.ReaderPlans).Query(t.Context(), row.query); err != nil {
			t.Errorf("control: legion_reader without its limit on settings: %s = %v, want an answer", row.what, err)
		}
	}
	if _, err := store.Client(telemetrytest.DispatchReader).Query(t.Context(), "SELECT 1 SETTINGS max_result_rows = 10"); err != nil {
		t.Errorf("legion_dispatch_reader lowering its row limit = %v, want an answer", err)
	}
	if threads := threadsOf(store.Query(t, telemetrytest.DispatchReader, "SELECT getSetting('max_threads') SETTINGS max_threads = 1")); threads != 1 {
		t.Errorf("legion_dispatch_reader lowering its thread count to 1 runs on %d threads, want 1", threads)
	}
	// max_threads = 0 is ClickHouse's own count of the server's cores, which the maximum of 2
	// refuses where the server has more than 2 and lets through where it has 2 or fewer: either
	// way, no query of the role runs on more than 2 threads.
	answer, err := store.Client(telemetrytest.DispatchReader).Query(t.Context(), "SELECT getSetting('max_threads') SETTINGS max_threads = 0")
	if err == nil {
		if threads := threadsOf(answer); threads < 1 || threads > 2 {
			t.Errorf("legion_dispatch_reader setting max_threads to 0 runs on %q threads, want 1 or 2", answer)
		}
	} else if !eventstoreaccess.IsCode(err, constraintViolation) {
		t.Errorf("legion_dispatch_reader setting max_threads to 0 = %v, want exception %d or an answer of at most 2 threads", err, constraintViolation)
	}
}

func TestStoreIngestionAndSchemaLogin(t *testing.T) {
	store := migratedStore(t)
	t.Run("TestTheSchemaLoginHoldsNoSettingsProfileGrant", func(t *testing.T) {
		schemaLoginHoldsNoSettingsProfileGrant(t, store)
	})
	t.Run("TestADispatchRowOfNoProjectCarriesItsOwnerAndParties", func(t *testing.T) {
		dispatchRowOwnerAndParties(t, store)
	})
	// The two ingestion cases use different subjects and row keys. Replace the GitHub view last.
	t.Run("TestAGithubRateMessageTakenTwiceIsOneRowAndOneOnTheRetiredSubjectIsNone", func(t *testing.T) {
		githubRateDuplicateAndRetiredSubject(t, store)
	})
}

// The schema login holds no CREATE SETTINGS PROFILE: Dispatch's read limits are the role
// legion_dispatch_reader's own settings, which TestTheReaderRolesReadTheStoreUnderTheirLimits
// reads, and no settings profile holds them. On ClickHouse 26.8 that grant alone would let a
// leaked schema password make a profile of readonly = 1 TO ALL, which makes every login read-only,
// is kept in Keeper, and the default user cannot drop. Under the current grants, building
// //bazel/clickhouse:state_migrated (which applies the migrations as legion_schema) refuses a
// migration that creates a settings profile with ACCESS_DENIED (497). The probe below catches a
// wider right, such as ACCESS MANAGEMENT, whose text need not name settings profiles.
func schemaLoginHoldsNoSettingsProfileGrant(t *testing.T, store *telemetrytest.Store) {
	if grants := store.Query(t, telemetrytest.Admin, "SHOW GRANTS FOR "+telemetrytest.Schema.User); strings.Contains(grants, "SETTINGS PROFILE") {
		t.Errorf("legion_schema holds %q, which names CREATE SETTINGS PROFILE: the migrations need no settings profile", grants)
	}
	t.Cleanup(func() {
		if err := store.Client(telemetrytest.Admin).Exec(context.Background(), "DROP SETTINGS PROFILE IF EXISTS legion_schema_probe"); err != nil {
			t.Errorf("drop the probe's settings profile: %v", err)
		}
	})
	if err := store.Client(telemetrytest.Schema).Exec(t.Context(), "CREATE SETTINGS PROFILE legion_schema_probe SETTINGS readonly = 1"); !eventstoreaccess.IsCode(err, accessDenied) {
		t.Errorf("legion_schema making a settings profile of readonly = 1 = %v, want ACCESS_DENIED", err)
	}
}

// threadsOf is the thread count getSetting('max_threads') answers, which ClickHouse writes as the
// number or as auto(<number>); -1 for an answer that holds no number.
func threadsOf(answer string) int {
	threads, err := strconv.Atoi(strings.Trim(strings.TrimSpace(answer), "'autoAUTO()"))
	if err != nil {
		return -1
	}
	return threads
}

// legion_reader holds readonly, the settings that migration 20261230150000_reader_settings lists and the two
// of earlier migrations, and no other. A query of its user may set the listed ones, may repeat a value that
// the role itself holds, and is refused another at its top level; in a subquery ClickHouse leaves another out
// with no error. Control: ReaderPlans, a user of the role without that limit, sets the others in both places.
func TestAReadersQuerySetsTheListedSettingsAlone(t *testing.T) {
	store := migratedStore(t)
	held := store.Query(t, telemetrytest.Admin, `SELECT concatWithSeparator(' ', setting_name, ifNull(value, '-'), ifNull(min, '-'), ifNull(max, '-'), ifNull(toString(writability), '-'))
		FROM system.settings_profile_elements WHERE role_name = 'legion_reader' ORDER BY setting_name`)
	if want := strings.Join([]string{
		"log_comment - - - CHANGEABLE_IN_READONLY", "max_execution_time - - - CHANGEABLE_IN_READONLY",
		"max_memory_usage - - - CHANGEABLE_IN_READONLY", "max_threads - - - CHANGEABLE_IN_READONLY",
		"output_format_json_quote_64bit_integers - - - CHANGEABLE_IN_READONLY",
		"query_plan_join_swap_table 0 - - -", "readonly 1 - - -", "use_query_condition_cache 0 - - -",
	}, "\n"); held != want {
		t.Errorf("legion_reader holds the settings\n%s\nwant\n%s", held, want)
	}
	const read = "SELECT count() FROM events.ci_runs_public SETTINGS "
	for _, taken := range []string{
		"log_comment = 'a read'", "max_execution_time = 30", "max_memory_usage = 1000000000", "max_threads = 1", "output_format_json_quote_64bit_integers = 1",
		"query_plan_join_swap_table = 0", "use_query_condition_cache = 0", // the role's own values
	} {
		store.Query(t, telemetrytest.Reader, read+taken)
	}
	const other = read + "max_block_size = 1000"
	if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), other); !eventstoreaccess.IsCode(err, readOnly) {
		t.Errorf("%s = %v, want exception %d", other, err, readOnly)
	}
	store.Query(t, telemetrytest.ReaderPlans, other)
	const nested = "SELECT * FROM (SELECT b.v FROM (SELECT 1 AS k) AS a LEFT JOIN (SELECT 2 AS k, 5 AS v) AS b ON a.k = b.k SETTINGS join_use_nulls = 1)"
	for _, row := range []struct {
		login eventstoreaccess.Login
		want  string
	}{{telemetrytest.Reader, "0"}, {telemetrytest.ReaderPlans, `\N`}} {
		if got := store.Query(t, row.login, nested); got != row.want {
			t.Errorf("%s: %s = %q, want %q", row.login.User, nested, got, row.want)
		}
	}
}

// ClickHouse's exception codes the limits answer with.
const (
	accessDenied        = 497
	tooManyRows         = 396
	tooManyBytes        = 307
	constraintViolation = 452
	readOnly            = 164
	memoryLimitExceeded = 241
)

// dispatchEvent is a row of Dispatch's event log as the outbox's route publishes it
// (telemetrytest.Publish's dispatch-outbox), of project on issue, or on the project where issue is
// empty. A session wrote it (dispatchEventBy names the writer).
func dispatchEvent(t *testing.T, id int64, project, issue, kind string, payload any) telemetrytest.Publish {
	t.Helper()
	return dispatchEventBy(t, id, project, issue, kind, payload, model.Actor{Kind: "session", ID: "ses_private_rule"})
}

// dispatchEventBy is dispatchEvent written by actor.
func dispatchEventBy(t *testing.T, id int64, project, issue, kind string, payload any, actor model.Actor) telemetrytest.Publish {
	t.Helper()
	event := model.Event{ID: id, Project: project, Type: kind, Actor: actor, CreatedAt: time.Now().UTC(), Payload: payload}
	if issue != "" {
		event.IssueKey = &issue
	}
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	return telemetrytest.Publish{Route: "dispatch-outbox", Event: data}
}

func dispatchEventOfNoProject(t *testing.T, id int64, issue, kind string, payload any, actor model.Actor) telemetrytest.Publish {
	t.Helper()
	subject, eventID := contracts.LegacyDispatchIssueSubject(issue, kind), fmt.Sprintf("dispatch-%d", id)
	body, err := json.Marshal(contracts.Envelope{
		EventID: eventID, Source: "dispatch", SourceEventID: fmt.Sprint(id), Topic: subject, DedupeKey: eventID,
		IssuedAt: time.Now().UnixMilli(), Payload: string(dispatchEventBy(t, id, "", issue, kind, payload, actor).Event), TraceID: eventID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return telemetrytest.Publish{Route: "stored", Subject: subject, Body: body}
}

// dispatchRecord is a step.recorded of project's issue as Dispatch publishes a record: a
// dispatch-outbox publish, which outbox.Envelope sends on
// notifications.dispatch.record.<PROJECT>.<KEY>.step.recorded alone, written by the project's
// daemon (dispatchRecordBy names the writer).
func dispatchRecord(t *testing.T, id int64, project, issue string) telemetrytest.Publish {
	t.Helper()
	return dispatchRecordBy(t, id, project, issue, model.Actor{Kind: "session", ID: "legion-daemon:" + project})
}

// dispatchRecordBy is dispatchRecord written by actor.
func dispatchRecordBy(t *testing.T, id int64, project, issue string, actor model.Actor) telemetrytest.Publish {
	t.Helper()
	return dispatchEventBy(t, id, project, issue, "step.recorded", map[string]any{"issue": issue, "role": "tester", "step": 1}, actor)
}

// privateRowsSeen counts what legion_reader reads of project PV and of the row of no project
// (event 9301): their rows in the two public views.
func privateRowsSeen(t *testing.T, store *telemetrytest.Store) int {
	t.Helper()
	answer := store.Query(t, telemetrytest.Reader, "SELECT (SELECT count() FROM events.dispatch_events_public WHERE project_key IN ('PV', '') OR event_id IN (9201, 9202, 9301)) + (SELECT count() FROM events.dispatch_records_public WHERE project_key = 'PV' OR event_id = 9203)")
	seen, err := strconv.Atoi(answer)
	if err != nil {
		t.Fatalf("legion_reader's count of the private rows answered %q", answer)
	}
	return seen
}

// The private rule (REFERENCE.md). Project PB is marked public (project.access_changed carrying
// visibility public) and has an issue event and a record; then project PV is made private and has
// an issue event and a record, each published through the outbox's route, and an issue event of no
// project is stored. Each reaches events.bus and its typed table; legion_reader reads PB's event and
// record in the public views and reads nothing of PV and nothing of the row of no project there;
// and events.bus_freshness counts, for the dispatch lane, PB's rows alone, with PB's newest
// written_at, though PV's rows were written later. An event of PB's issue whose reason was given on
// an issue of PV is left out, also when the event was stored without that reason because it was too
// large to send, and one whose reason was given on an issue of PB is not. A result.superseded that
// repeats a commit, as an earlier build stored it, is left out; one without a commit is not, and
// neither is the result.recorded of an issue of PB.
// legion_reader's own condition runs on no row left out: a cast that fails on the private reason
// alone fails on nothing. Controls: with the view's rule in WHERE that cast prints the reason in its
// error; and dispatch_events_public rewritten without its visibility filter shows legion_reader PV's
// rows, so the private check can fail.
func TestAPrivateProjectsRowsReachNoViewLegionReaderReads(t *testing.T) {
	store := migratedStore(t)
	issue := map[string]any{"changed": []string{"status"}, "status": "in_progress"}
	reasoned := func(reason, kind, cause string) model.IssueEventPayload {
		payload := model.IssueEventPayload{Issue: model.Issue{Key: "PB-1", Status: "done"}}
		if reason != "" {
			payload.Reason = &reason
		}
		if cause != "" {
			payload.Cause = &model.IssueEventCause{Kind: kind, Issue: cause}
		}
		return payload
	}
	for _, publish := range []telemetrytest.Publish{
		dispatchEvent(t, 9100, "PB", "", "project.access_changed", model.ProjectAccessEventPayload{Project: "PB", Change: model.AccessVisibilityChanged, Visibility: model.ProjectPublic}),
		dispatchEvent(t, 9101, "PB", "PB-1", "issue.updated", issue),
		dispatchRecord(t, 9102, "PB", "PB-1"),
		dispatchEvent(t, 9103, "PB", "PB-1", "issue.closed", reasoned("private words", "status", "PV-1")),
		dispatchEvent(t, 9104, "PB", "PB-1", "issue.updated", reasoned("private words", "status", "PV-1")),
		dispatchEvent(t, 9105, "PB", "PB-1", "issue.closed", reasoned("public words", "status", "PB-2")),
		dispatchEvent(t, 9106, "PB", "PB-1", "issue.updated", reasoned("own words", "", "")),
		dispatchEvent(t, 9107, "PB", "PB-1", "issue.updated", reasoned("", "rank", "PV-1")),
		dispatchEvent(t, 9108, "PB", "PB-1", "issue.closed", reasoned("", "status", "PV-1")),
		dispatchEvent(t, 9109, "PB", "PB-1", "result.superseded", map[string]any{"result_id": "r-3", "supersedes": "r-2", "check_block_id": "c-close", "commit_sha": strings.Repeat("a", 40)}),
		dispatchEvent(t, 9110, "PB", "PB-1", "result.superseded", map[string]any{"result_id": "r-3", "supersedes": "r-2", "check_block_id": "c-close"}),
		dispatchEvent(t, 9111, "PB", "PB-1", "result.recorded", map[string]any{"result_id": "r-3", "issue": "PB-1", "check_issue": "PB-1", "check_block_id": "c-close", "commit_sha": strings.Repeat("a", 40)}),
	} {
		telemetrytest.Direct(t, store, publish)
	}
	store.Settle(t)
	for _, publish := range []telemetrytest.Publish{
		dispatchEvent(t, 9201, "PV", "", "project.access_changed", model.ProjectAccessEventPayload{Project: "PV", Change: model.AccessVisibilityChanged, Visibility: model.ProjectPrivate}),
		dispatchEvent(t, 9202, "PV", "PV-1", "issue.updated", issue),
		dispatchRecord(t, 9203, "PV", "PV-1"),
		dispatchEventOfNoProject(t, 9301, "LEGACY-1", "issue.updated", issue, model.Actor{Kind: "session", ID: "ses_private_rule"}),
	} {
		telemetrytest.Direct(t, store, publish)
	}
	store.Settle(t)

	if stored := count(t, store, "SELECT uniqExact(JSONExtractString(body, 'source_event_id')) FROM events.bus WHERE JSONExtractString(body, 'source_event_id') IN ('9100', '9101', '9102', '9201', '9202', '9203', '9301')"); stored != 7 {
		t.Fatalf("events.bus holds %d of the 7 events published, want each", stored)
	}
	if typed := count(t, store, "SELECT uniqExact(event_id) FROM events.dispatch_events WHERE event_id IN (9100, 9101, 9201, 9202, 9301)") +
		count(t, store, "SELECT uniqExact(event_id) FROM events.dispatch_records WHERE event_id IN (9102, 9203)"); typed != 7 {
		t.Fatalf("the typed tables hold %d of the 7 events, want each, so a view's want of a row is its filter's doing", typed)
	}
	if visibility := store.Query(t, telemetrytest.Admin, "SELECT argMax(visibility, (event_id, is_snapshot)) FROM events.project_visibility WHERE project_key = 'PV'"); visibility != model.ProjectPrivate {
		t.Fatalf("events.project_visibility gives PV %q, want private", visibility)
	}
	if seen := privateRowsSeen(t, store); seen != 0 {
		t.Errorf("legion_reader reads %d rows of private project PV or of no project in the public views, want none", seen)
	}
	if public := count(t, store, "SELECT count() FROM events.dispatch_events_public WHERE event_id = 9101") + count(t, store, "SELECT count() FROM events.dispatch_records_public WHERE event_id = 9102"); public < 2 {
		t.Errorf("the public views hold %d rows of PB's event and record, want both", public)
	}
	if reader := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.dispatch_events_public WHERE event_id = 9101"); reader == "0" {
		t.Errorf("legion_reader reads no row of public project PB's event")
	}
	const moves = "SELECT arrayStringConcat(arraySort(groupUniqArray(toString(event_id))), ',') FROM events.%s WHERE event_id BETWEEN 9103 AND 9108"
	if stored := store.Query(t, telemetrytest.Admin, fmt.Sprintf(moves, "dispatch_events")); stored != "9103,9104,9105,9106,9107,9108" {
		t.Fatalf("events.dispatch_events holds %s of the six moves of PB-1, want each", stored)
	}
	if seen := store.Query(t, telemetrytest.Reader, fmt.Sprintf(moves, "dispatch_events_public")); seen != "9105,9106,9107" {
		t.Errorf("legion_reader reads events %s of PB-1, want 9105,9106,9107: 9103, 9104 and 9108 name private PV-1, whose reason they carry or left out", seen)
	}
	const results = "SELECT arrayStringConcat(arraySort(groupUniqArray(toString(event_id))), ',') FROM events.%s WHERE event_id BETWEEN 9109 AND 9111"
	if stored := store.Query(t, telemetrytest.Admin, fmt.Sprintf(results, "dispatch_events")); stored != "9109,9110,9111" {
		t.Fatalf("events.dispatch_events holds %s of the three result events of PB-1, want each", stored)
	}
	if seen := store.Query(t, telemetrytest.Reader, fmt.Sprintf(results, "dispatch_events_public")); seen != "9110,9111" {
		t.Errorf("legion_reader reads result events %s of PB-1, want 9110,9111: 9109 is a result.superseded that repeats a commit", seen)
	}
	castPrivateReason := func() error {
		_, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events.dispatch_events_public WHERE toUInt32(if(position(JSONExtractString(payload, 'reason'), 'private') > 0, JSONExtractString(payload, 'reason'), '0')) = 1")
		return err
	}
	if err := castPrivateReason(); err != nil {
		t.Errorf("legion_reader's cast ran on a reason that dispatch_events_public leaves out: %v", err)
	}
	restore := changedView(t, store, "dispatch_events_public", "PREWHERE ", "WHERE ")
	if err := castPrivateReason(); err == nil || !strings.Contains(err.Error(), "private words") {
		t.Errorf("control: with dispatch_events_public's rule in WHERE, legion_reader's cast answers %v, want an error that prints the private reason", err)
	}
	restore()

	// The freshness of the dispatch lane, as legion_reader reads it, is PB's rows alone, without
	// the three whose reason was given on PV-1 and the result.superseded that repeats a commit.
	freshness := store.Query(t, telemetrytest.Reader, "SELECT sum(row_count), toString(max(newest_written_at)) FROM events.bus_freshness WHERE stream = 'ENVOY_NOTIFICATIONS' AND lane = 'dispatch'")
	public := store.Query(t, telemetrytest.Admin, "SELECT count(), toString(max(written_at)) FROM (SELECT written_at FROM events.dispatch_events WHERE project_key = 'PB' AND event_id NOT IN (9103, 9104, 9108, 9109) UNION ALL SELECT written_at FROM events.dispatch_records WHERE project_key = 'PB')")
	if freshness != public || strings.HasPrefix(freshness, "0\t") {
		t.Errorf("events.bus_freshness gives the dispatch lane %q (rows, newest written_at), want PB's rows that legion_reader may see alone, %q", freshness, public)
	}
	if later := store.Query(t, telemetrytest.Admin, "SELECT (SELECT max(written_at) FROM events.dispatch_events WHERE project_key = 'PV') > (SELECT max(written_at) FROM events.dispatch_events WHERE project_key = 'PB')"); later != "1" {
		t.Fatalf("PV's rows were not written after PB's, so the freshness check cannot tell PV's newest from PB's")
	}
	t.Logf("events.bus_freshness, dispatch lane, as legion_reader reads it: %s", freshness)

	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "CREATE OR REPLACE VIEW events.dispatch_events_public DEFINER = CURRENT_USER SQL SECURITY DEFINER AS "+
		"SELECT event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at "+
		"FROM events.dispatch_events WHERE project_key != ''"); err != nil {
		t.Fatal(err)
	}
	if seen := privateRowsSeen(t, store); seen == 0 {
		t.Errorf("control: with dispatch_events_public's private filter removed, legion_reader reads no row of PV, so the private check cannot fail")
	}
}

// knownRowsSeen counts what legion_reader reads of project NV's events in dispatch_events_public.
func knownRowsSeen(t *testing.T, store *telemetrytest.Store) int {
	t.Helper()
	answer := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.dispatch_events_public WHERE project_key = 'NV'")
	seen, err := strconv.Atoi(answer)
	if err != nil {
		t.Fatalf("legion_reader's count of NV's rows answered %q", answer)
	}
	return seen
}

// The views keep a project out until its visibility is known, and a project's newest visibility
// row decides it, by (event_id, is_snapshot). Project NV has an issue event and no visibility row:
// legion_reader reads none of it, though the event is in events.dispatch_events. A boot snapshot
// row marking NV public at event 9400 (telemetry.StoreSnapshot) lets legion_reader read it; NV's
// stream row of an earlier change, private at 9300, does not outrank the snapshot; and NV made
// private by a change at 9500, above the snapshot's id, keeps it out again. The first check is the
// fail-closed rule's control: with no row the view shows nothing, so the reads after the snapshot
// show rows the snapshot let in.
func TestTheViewsKeepAProjectOutUntilItsVisibilityIsKnown(t *testing.T) {
	store := migratedStore(t)
	issue := map[string]any{"changed": []string{"status"}, "status": "in_progress"}
	telemetrytest.Direct(t, store, dispatchEvent(t, 9401, "NV", "NV-1", "issue.updated", issue))
	store.Settle(t)
	if typed := count(t, store, "SELECT count() FROM events.dispatch_events WHERE event_id = 9401"); typed == 0 {
		t.Fatalf("events.dispatch_events holds no row of NV's event, so the view's want of it is not its filter's doing")
	}
	if seen := knownRowsSeen(t, store); seen != 0 {
		t.Errorf("legion_reader reads %d rows of NV, whose visibility the store does not hold, want none", seen)
	}

	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{{Project: "NV", Visibility: model.ProjectPublic, EventID: 9400}}); err != nil {
		t.Fatalf("store NV's snapshot row: %v", err)
	}
	if snapshot := store.Query(t, telemetrytest.Admin, "SELECT visibility, event_id, is_snapshot FROM events.project_visibility WHERE project_key = 'NV'"); snapshot != "public\t9400\t1" {
		t.Fatalf("events.project_visibility holds %q for NV, want the snapshot row public at 9400", snapshot)
	}
	if seen := knownRowsSeen(t, store); seen == 0 {
		t.Errorf("legion_reader reads no row of NV after the snapshot marked it public")
	}

	telemetrytest.Direct(t, store, dispatchEvent(t, 9300, "NV", "", "project.access_changed", model.ProjectAccessEventPayload{Project: "NV", Change: model.AccessVisibilityChanged, Visibility: model.ProjectPrivate}))
	store.Settle(t)
	if seen := knownRowsSeen(t, store); seen == 0 {
		t.Errorf("legion_reader reads no row of NV after a change older than the snapshot (9300 < 9400) made it private: the older change outranks the snapshot")
	}

	telemetrytest.Direct(t, store, dispatchEvent(t, 9500, "NV", "", "project.access_changed", model.ProjectAccessEventPayload{Project: "NV", Change: model.AccessVisibilityChanged, Visibility: model.ProjectPrivate}))
	store.Settle(t)
	if seen := knownRowsSeen(t, store); seen != 0 {
		t.Errorf("legion_reader reads %d rows of NV after a change newer than the snapshot (9500 > 9400) made it private, want none", seen)
	}
}

//nolint:paralleltest // it takes the one shared event store, whose tests must run serially.
func TestAnEmptyBootStoresTheFirstSnapshotAfterAStreamRow(t *testing.T) {
	options := telemetrytest.EnvOptions()
	options.KeepSchema = true
	store := sharedStore.Start(t, options)
	ctx := t.Context()
	cfg := telemetry.Config{URL: store.URL, Schema: telemetrytest.Schema}
	if !telemetry.Run(ctx, cfg, telemetrytest.Unlocked, clock.Real(), time.Hour) {
		t.Fatal("the boot did not end its migrations")
	}
	stored := telemetry.NewSnapshot(cfg)
	if projects, err := stored.Update(ctx, func(context.Context) ([]telemetry.Visibility, error) { return nil, nil }, true); err != nil || projects != 0 {
		t.Fatalf("the pass of an empty boot stored %d projects, %v; want none", projects, err)
	}
	store.StartReader(t)
	store.GrantReaders(t)
	if rows := count(t, store, "SELECT count() FROM events.project_visibility"); rows != 0 {
		t.Fatalf("after empty boot, events.project_visibility holds %d rows, want none", rows)
	}

	if err := store.Client(telemetrytest.Admin).Exec(ctx, "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+
		githubLaneRows(t, pullRequestOf("acme/loose", "loose-pr"))); err != nil {
		t.Fatalf("insert a GitHub delivery row: %v", err)
	}
	if storedDeliveries := store.Query(t, telemetrytest.Admin, "SELECT arraySort(groupArray(event_id)) FROM events.github_deliveries"); storedDeliveries != "['loose-pr']" {
		t.Fatalf("events.github_deliveries holds %s, want ['loose-pr']", storedDeliveries)
	}
	seen := func() string {
		t.Helper()
		return store.Query(t, telemetrytest.Reader, "SELECT arraySort(groupArray(event_id)) FROM events.github_deliveries_public")
	}
	if got := seen(); got != "[]" {
		t.Fatalf("before any snapshot, events.github_deliveries_public shows %s, want []", got)
	}

	telemetrytest.Direct(t, store, dispatchEvent(t, 1, "FS", "", "project.created", model.ProjectCreatedPayload{
		Project:    model.Project{Key: "FS", Name: "First"},
		Visibility: model.ProjectPublic,
	}))
	store.Settle(t)
	if rows := store.Query(t, telemetrytest.Admin, "SELECT groupUniqArray((event_id, is_snapshot, visibility)) FROM events.project_visibility WHERE project_key = 'FS'"); rows != "[(1,0,'public')]" {
		t.Fatalf("after project.created, events.project_visibility holds %s for FS, want [(1,0,'public')]", rows)
	}
	if got := seen(); got != "[]" {
		t.Fatalf("with only a stream row and no snapshot, events.github_deliveries_public shows %s, want []", got)
	}

	read := func(context.Context) ([]telemetry.Visibility, error) {
		return []telemetry.Visibility{{Project: "FS", Visibility: model.ProjectPublic, EventID: 1}}, nil
	}
	if changed, err := stored.Update(ctx, read, true); err != nil || changed != 1 {
		t.Fatalf("first refresh after project.created stored %d projects, %v; want 1", changed, err)
	}
	if snapshots := count(t, store, "SELECT count() FROM events.project_visibility WHERE project_key = 'FS' AND is_snapshot = 1 AND event_id = 1"); snapshots != 1 {
		t.Fatalf("events.project_visibility holds %d snapshot rows for FS at event 1, want 1", snapshots)
	}
	if got := seen(); got != "['loose-pr']" {
		t.Errorf("after the first snapshot, events.github_deliveries_public shows %s, want ['loose-pr']", got)
	}

	if changed, err := stored.Update(ctx, read, true); err != nil || changed != 0 {
		t.Errorf("second unchanged refresh stored %d projects, %v; want 0", changed, err)
	}
	if snapshots := count(t, store, "SELECT count() FROM events.project_visibility WHERE project_key = 'FS' AND is_snapshot = 1"); snapshots != 1 {
		t.Errorf("after the second unchanged refresh, events.project_visibility holds %d snapshot rows for FS, want 1", snapshots)
	}
}

// busInRows returns the shared one-record cases and a refused delivery as
// JSONEachRow for events.bus_in, plus their row count.
func busInRows(t *testing.T) (string, int) {
	t.Helper()
	type row struct {
		Stream  string `json:"stream"`
		Subject string `json:"subject"`
		Body    string `json:"body"`
	}
	rows := []row{{Stream: "ENVOY_NOTIFICATIONS", Subject: "notifications.envoy.refused_message_end.ses_writer",
		Body: `{"session_id":"ses_writer","stream_id":"ENVOY_NOTIFICATIONS","stream_seq":7,"end":"done","classes":[]}`}}
	dirs, err := filepath.Glob(filepath.Join("testdata", "one-record", "*"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("read the cases: %v, %d", err, len(dirs))
	}
	for _, dir := range dirs {
		loaded, err := telemetrytest.LoadCase(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, publish := range loaded.Publishes {
			messages, err := publish.Messages()
			if err != nil {
				t.Fatal(err)
			}
			for _, message := range messages {
				stream := "ENVOY_NOTIFICATIONS"
				if strings.HasPrefix(message.Subject, "notifications.ci.") {
					stream = "ENVOY_CI_EVENTS"
				}
				rows = append(rows, row{Stream: stream, Subject: message.Subject, Body: string(message.Data)})
			}
		}
	}
	var lines strings.Builder
	for _, each := range rows {
		line, err := json.Marshal(each)
		if err != nil {
			t.Fatal(err)
		}
		lines.Write(line)
		lines.WriteByte('\n')
	}
	return lines.String(), len(rows)
}

// The reader's role, legion_bus_writer, as Connect holds it: it reads events.bus_in, which holds no
// row, and is refused a read of events.bus and of every other table and view, and an insert into
// events.bus. Its one insert into events.bus_in of every case's messages reaches events.bus, each
// row with one written_at, the store's clock at the insert, and reaches every typed table, through
// views that insert as their definer; the same insert again is each row again, as a delivery the
// bus made again must be. Every materialized view of events, the refreshable ones too, has the schema
// login as its definer. A view the insert passes through (events.bus_in's, those into the typed
// tables, those further on) made with neither DEFINER nor SQL SECURITY is stored with no SQL SECURITY
// and still passes the insert, under no login's right to insert, so the insert's arrival cannot show
// the missing clause; a refreshable one has its creator as definer. The sleep view on events.bus
// (Store.HoldAcks) still holds the reader's insert, and so its acknowledgement, until the stream
// delivers the message again, and that second delivery is a row too.
// Control: events.bus_in's view given a definer that may not insert into events.bus refuses the
// same insert (ACCESS_DENIED), so the definer's rights are what carry it. The control sets the
// view's definer itself, so the stored definers are read before it.
func TestTheBusWriterReachesEveryTypedTableThroughBusIn(t *testing.T) {
	store := migratedStore(t)
	ctx := t.Context()
	writer := store.Client(telemetrytest.Connect)
	if answer, err := writer.Query(ctx, "SELECT count() FROM events.bus_in"); err != nil || strings.TrimSpace(answer) != "0" {
		t.Errorf("legion_bus_writer reading events.bus_in = %q, %v; want 0 rows", answer, err)
	}
	for _, table := range []string{"bus", "dispatch_events", "legion_state_events", "ci_jobs", "dispatch_events_public", "bus_freshness", "project_visibility", "legion_schema_versions"} {
		if _, err := writer.Query(ctx, "SELECT count() FROM events."+table); !eventstoreaccess.IsCode(err, accessDenied) {
			t.Errorf("legion_bus_writer reading events.%s = %v, want ACCESS_DENIED", table, err)
		}
	}
	if err := writer.Exec(ctx, "INSERT INTO events.bus (stream, subject, body) VALUES ('ENVOY_NOTIFICATIONS', 'notifications.legion.writer.state', '{}')"); !eventstoreaccess.IsCode(err, accessDenied) {
		t.Errorf("legion_bus_writer inserting into events.bus = %v, want ACCESS_DENIED", err)
	}

	rows, inserted := busInRows(t)
	insert := "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n" + rows
	began := store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC')")
	if err := writer.Exec(ctx, insert); err != nil {
		t.Fatalf("legion_bus_writer inserting %d rows into events.bus_in: %v", inserted, err)
	}
	written := store.Query(t, telemetrytest.Admin, "SELECT count(), uniqExact(written_at), min(written_at) >= toDateTime64('"+began+"', 3, 'UTC') FROM events.bus")
	if want := fmt.Sprintf("%d\t1\t1", inserted); written != want {
		t.Errorf("events.bus after one insert of %d rows into events.bus_in: %q (rows, distinct written_at, written since the insert began), want %q", inserted, written, want)
	}
	for _, table := range slices.Sorted(maps.Keys(telemetrytest.TypedTables)) {
		if rows := count(t, store, "SELECT count() FROM events."+table+" WHERE written_at >= toDateTime64('"+began+"', 3, 'UTC')"); rows == 0 {
			t.Errorf("events.%s holds no row of legion_bus_writer's insert into events.bus_in", table)
		}
	}
	reached, undefined := map[string]bool{}, []string{}
	for line := range strings.Lines(store.Query(t, telemetrytest.Admin, "SELECT name, target_database || '.' || target_table, definer FROM system.tables WHERE database = 'events' AND engine = 'MaterializedView' ORDER BY name")) {
		view := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(view) != 3 {
			t.Fatalf("system.tables row of a materialized view of events: %q, want name, target and definer", line)
		}
		reached[view[1]] = true
		if view[2] != telemetrytest.Schema.User {
			undefined = append(undefined, view[0])
		}
	}
	for _, table := range append([]string{"bus"}, slices.Sorted(maps.Keys(telemetrytest.TypedTables))...) {
		if !reached["events."+table] {
			t.Errorf("UNKNOWN: no materialized view of events writes into events.%s, so the definers on legion_bus_writer's way there were not read", table)
		}
	}
	if len(undefined) > 0 {
		t.Errorf("materialized views of events not stored with %s as their definer: %v", telemetrytest.Schema.User, undefined)
	}
	// The same insert again, as the reader makes it for a batch the bus delivered again: each of its
	// rows is a row of events.bus again, since no table of the store drops a block as a copy.
	if err := writer.Exec(ctx, insert); err != nil {
		t.Fatalf("legion_bus_writer inserting the same %d rows into events.bus_in again: %v", inserted, err)
	}
	if again := count(t, store, "SELECT count() FROM events.bus"); again != 2*inserted {
		t.Errorf("events.bus holds %d rows after the same insert of %d rows twice, want %d: a delivery the bus made again is a row again", again, inserted, 2*inserted)
	}

	daemon, err := telemetrytest.LoadCase(filepath.Join("testdata", "one-record", "daemon-state"))
	if err != nil {
		t.Fatal(err)
	}
	messages, err := daemon.Publishes[0].Messages()
	if err != nil || len(messages) != 1 {
		t.Fatalf("the daemon-state case's first publish makes %d messages, %v; want one", len(messages), err)
	}
	subject := messages[0].Subject
	held := store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC')")
	release := store.HoldAcks(t, []string{subject}, time.Second, 2500*time.Millisecond)
	defer release()
	telemetrytest.Direct(t, store, daemon.Publishes[0])
	// The first insert takes 2.5 s, so the durable's 1 s wait expires and the
	// durable delivers the same message again.
	copies := testwait.Until(t, "the stream's second delivery of "+subject+" inserted into events.bus: the sleep view must hold the reader's acknowledgement past the durable's wait", func() (int, bool) {
		found := count(t, store, "SELECT count() FROM events.bus WHERE subject = '"+subject+"' AND written_at >= toDateTime64('"+held+"', 3, 'UTC')")
		return found, found >= 2
	})
	store.Settle(t)
	if holds := count(t, store, "SELECT count() FROM control.held"); holds != 1 {
		t.Errorf("the stream delivered %d copies, but the reader delayed %d inserts; want one delay", copies, holds)
	}
	t.Logf("%s: one publish, held by the sleep view on events.bus, inserted %d times by the reader", subject, copies)
	release()

	// The control: the same view with a definer that may read events.bus_in and may not insert
	// into events.bus refuses the same insert, so the definer's rights, not the inserting login's,
	// carry the insert into events.bus.
	store.StopReader(t)
	admin := store.Client(telemetrytest.Admin)
	t.Cleanup(func() {
		// ClickHouse refuses to drop a user that defines a view, so the view goes first.
		for _, statement := range []string{"DROP VIEW IF EXISTS events.bus_in_mv SYNC", "DROP USER IF EXISTS legion_weak_definer"} {
			if err := admin.Exec(context.Background(), statement); err != nil {
				t.Errorf("drop the control's definer: %s: %v", statement, err)
			}
		}
	})
	for _, statement := range []string{
		"CREATE USER IF NOT EXISTS legion_weak_definer IDENTIFIED WITH sha256_password BY 'weak'",
		"GRANT SELECT ON events.bus_in TO legion_weak_definer",
		"ALTER TABLE events.bus_in_mv MODIFY SQL SECURITY DEFINER DEFINER = legion_weak_definer",
	} {
		if err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("control: %s: %v", statement, err)
		}
	}
	if err := writer.Exec(ctx, insert); !eventstoreaccess.IsCode(err, accessDenied) {
		t.Errorf("control: legion_bus_writer's insert through events.bus_in's view with a definer that may not insert into events.bus = %v, want ACCESS_DENIED", err)
	}
}

//nolint:paralleltest // it takes the one shared event store, whose tests must run serially.
func TestTheNextPassCorrectsSnapshotRowsOfOneInstant(t *testing.T) {
	store := migratedStoreNoReader(t)
	ctx := t.Context()
	admin := store.Client(telemetrytest.Admin)
	exec := func(t *testing.T, statement string) {
		t.Helper()
		if err := admin.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(t, "SYSTEM STOP MERGES events.project_visibility")

	type tiedProject struct {
		key                     string
		first, second, database []string
	}
	cases := []struct {
		name     string
		merged   bool
		projects []tiedProject
	}{
		{"one row lacks a repository of the other", false, []tiedProject{
			{"PA", []string{"pa/a"}, []string{"pa/a", "pa/b"}, []string{"pa/a", "pa/b"}},
			{"PB", []string{"pb/a", "pb/b"}, []string{"pb/a"}, []string{"pb/a", "pb/b"}},
		}},
		{"each row lacks a repository of the other", false, []tiedProject{
			{"PC", []string{"pc/a"}, []string{"pc/b"}, []string{"pc/a", "pc/b"}},
			{"PD", []string{"pd/b"}, []string{"pd/a"}, []string{"pd/a", "pd/b"}},
		}},
		{"a merge kept one row of the two", true, []tiedProject{
			{"PE", []string{"pe/a"}, []string{"pe/a", "pe/b"}, []string{"pe/a", "pe/b"}},
			{"PF", []string{"pf/a", "pf/b"}, []string{"pf/a"}, []string{"pf/a", "pf/b"}},
		}},
	}

	var runs, jobs []string
	for _, tied := range cases {
		for _, project := range tied.projects {
			for _, repository := range project.database {
				runs = append(runs, "('"+repository+"', 1, 1, 'completed', 3, 'success', 'CI', 'push', '2026-12-15 10:00:00', '2026-12-15 10:10:00', now64(3), now64(3))")
				jobs = append(jobs, "('"+repository+"', 1, 1, 1, 'completed', 4, 'success', 'build', 'CI', '2026-12-15 10:01:00', '2026-12-15 10:09:00', now64(3), now64(3))")
			}
		}
	}
	exec(t, "INSERT INTO events.ci_runs (repository, run_id, run_attempt, action, action_rank, conclusion, name, event, run_started_at, updated_at, received_at, written_at) VALUES "+strings.Join(runs, ", "))
	exec(t, "INSERT INTO events.ci_jobs (repository, run_id, run_attempt, job_id, action, action_rank, conclusion, name, workflow_name, started_at, completed_at, received_at, written_at) VALUES "+strings.Join(jobs, ", "))

	array := func(repositories []string) string { return "['" + strings.Join(repositories, "','") + "']" }
	snapshot := telemetry.SnapshotOf(store.Client(telemetrytest.Schema))
	for _, tied := range cases {
		t.Run(tied.name, func(t *testing.T) {
			var first, second, keys, repositories []string
			var database []telemetry.Visibility
			row := func(project string, listed []string) string {
				return "('" + project + "', 'private', 9702, 1, " + array(listed) + ", '2026-12-02 00:00:00.007')"
			}
			for _, project := range tied.projects {
				first, second = append(first, row(project.key, project.first)), append(second, row(project.key, project.second))
				keys, repositories = append(keys, project.key), append(repositories, project.database...)
				database = append(database, telemetry.Visibility{Project: project.key, Visibility: model.ProjectPrivate, EventID: 9702, Repositories: project.database})
			}
			for _, rows := range [][]string{first, second} {
				exec(t, "INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, repositories, written_at) VALUES "+strings.Join(rows, ", "))
			}
			if tied.merged {
				exec(t, "SYSTEM START MERGES events.project_visibility")
				testwait.Until(t, "a merge to keep one snapshot row of each project", func() (int, bool) {
					exec(t, "OPTIMIZE TABLE events.project_visibility FINAL")
					rows := count(t, store, "SELECT count() FROM events.project_visibility WHERE has("+array(keys)+", project_key)")
					return rows, rows == len(keys)
				})
			}

			read := func(context.Context) ([]telemetry.Visibility, error) { return database, nil }
			stored, err := snapshot.Update(ctx, read, true)
			if err != nil {
				t.Fatalf("the first Update: %v", err)
			}
			wantStored := len(keys)
			if tied.merged {
				wantStored = 1
			}
			if stored != wantStored {
				t.Errorf("the first Update stored %d rows, want %d", stored, wantStored)
			}
			if hidden := store.Query(t, telemetrytest.Admin, "SELECT arraySort(groupArray(repository)) FROM events.private_repositories WHERE has("+array(keys)+", upper(splitByChar('/', repository)[1]))"); hidden != array(repositories) {
				t.Errorf("after the first Update events.private_repositories lists %s, want %s", hidden, array(repositories))
			}
			for _, project := range tied.projects {
				for _, view := range []string{"project_ci_runs", "project_ci_jobs"} {
					if listed := store.Query(t, telemetrytest.DispatchReader, "SELECT arraySort(groupUniqArray(repository)) FROM events."+view+"(project = '"+project.key+"', "+readsWindow+")"); listed != array(project.database) {
						t.Errorf("after the first Update events.%s of %s gives the repositories %s, want %s", view, project.key, listed, array(project.database))
					}
				}
			}
			if stored, err := snapshot.Update(ctx, read, true); err != nil || stored != 0 {
				t.Errorf("the second Update stored %d rows, %v; want none", stored, err)
			}
		})
	}
}

// tiedRowsSeen counts what legion_reader reads of project PT on threads threads: its rows in
// dispatch_events_public and dispatch_records_public, and the rows of bus_freshness's dispatch
// lane, which holds PT's rows alone in the store of the test that reads it.
func tiedRowsSeen(t *testing.T, store *telemetrytest.Store, threads int) int {
	t.Helper()
	answer := store.Query(t, telemetrytest.Reader, fmt.Sprintf("SELECT (SELECT count() FROM events.dispatch_events_public WHERE project_key = 'PT') + "+
		"(SELECT count() FROM events.dispatch_records_public WHERE project_key = 'PT') + "+
		"(SELECT count() FROM events.bus_freshness WHERE lane = 'dispatch') SETTINGS max_threads = %d", threads))
	seen, err := strconv.Atoi(answer)
	if err != nil {
		t.Fatalf("legion_reader's count of PT's rows answered %q", answer)
	}
	return seen
}

// Two boots' snapshot rows of one project at one event id: a project made private between two
// boots by a write that appends no event (access/store.go names the SQL statement it supports) is
// stored public by the first boot's snapshot and private by the second's, both at the id of its
// newest visibility event, beside the stream row of that event. With merges stopped on
// events.project_visibility and on its ranked copy (events.project_visibility_ranked, which
// events.public_projects reads), so the three rows stand in three parts of each as they do until a
// merge, the project's newest row by (event_id, is_snapshot, written_at) is the later snapshot's:
// legion_reader reads none of PT's rows on 1, 2 or 4 threads. Control: events.public_projects made
// to rank the ranked copy's rows by (event_id, is_snapshot) alone, with no FINAL to fold the two
// snapshot rows of one key and no written_at to break their tie, shows legion_reader PT's rows.
func TestALaterBootsSnapshotOutranksAnEarlierOneAtTheSameEventID(t *testing.T) {
	options := telemetrytest.EnvOptions()
	options.KeepSchema = true
	store := sharedStore.Start(t, options)
	store.Migrate(t)
	store.GrantReaders(t)
	ctx := t.Context()
	admin := store.Client(telemetrytest.Admin)
	for _, table := range []string{"project_visibility", "project_visibility_ranked"} {
		if err := admin.Exec(ctx, "SYSTEM STOP MERGES events."+table); err != nil {
			t.Fatalf("stop events.%s's merges: %v", table, err)
		}
	}
	issue := map[string]any{"changed": []string{"status"}, "status": "in_progress"}
	for _, publish := range []telemetrytest.Publish{
		dispatchEvent(t, 9601, "PT", "", "project.access_changed", model.ProjectAccessEventPayload{Project: "PT", Change: model.AccessVisibilityChanged, Visibility: model.ProjectPublic}),
		dispatchEvent(t, 9602, "PT", "PT-1", "issue.updated", issue),
		dispatchRecord(t, 9603, "PT", "PT-1"),
	} {
		telemetrytest.Direct(t, store, publish)
	}
	store.Settle(t)
	schema := store.Client(telemetrytest.Schema)
	for _, visibility := range []string{model.ProjectPublic, model.ProjectPrivate} {
		// Two boots' snapshots are minutes apart; here each row waits until ClickHouse's clock has
		// passed the rows before it, so the two rows' written_at, which counts milliseconds, differ.
		store.AwaitLaterVisibilityWrite(t)
		if err := telemetry.StoreSnapshot(ctx, schema, []telemetry.Visibility{{Project: "PT", Visibility: visibility, EventID: 9601}}); err != nil {
			t.Fatalf("store PT's %s snapshot row: %v", visibility, err)
		}
	}
	if rows := store.Query(t, telemetrytest.Admin, "SELECT groupArray((event_id, is_snapshot, visibility)) FROM (SELECT event_id, is_snapshot, visibility FROM events.project_visibility WHERE project_key = 'PT' GROUP BY event_id, is_snapshot, visibility ORDER BY min(written_at))"); rows != "[(9601,0,'public'),(9601,1,'public'),(9601,1,'private')]" {
		t.Fatalf("events.project_visibility holds PT's rows %s, want its stream row, then a public and a private snapshot row at 9601", rows)
	}
	for _, table := range []string{"project_visibility", "project_visibility_ranked"} {
		if parts := count(t, store, "SELECT count() FROM system.parts WHERE database = 'events' AND table = '"+table+"' AND active"); parts < 3 {
			t.Fatalf("events.%s's rows stand in %d parts, want 3: a merge ran, so the rows do not stand as they do until one", table, parts)
		}
	}
	for _, threads := range []int{1, 2, 4} {
		if seen := tiedRowsSeen(t, store, threads); seen != 0 {
			t.Errorf("on %d threads legion_reader reads %d rows of PT, which the later boot's snapshot made private, want none", threads, seen)
		}
	}

	original := timelineStatement(t, "CREATE OR REPLACE VIEW events.public_projects\n")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := schema.Exec(ctx, original); err != nil {
			t.Errorf("restore events.public_projects: %v", err)
		}
	})
	if err := admin.Exec(ctx, "CREATE OR REPLACE VIEW events.public_projects DEFINER = CURRENT_USER SQL SECURITY DEFINER AS "+
		"SELECT project_key FROM events.project_visibility_ranked GROUP BY project_key HAVING argMax(visibility, (event_id, is_snapshot)) = 'public'"); err != nil {
		t.Fatalf("control: rank the ranked copy by (event_id, is_snapshot) alone: %v", err)
	}
	shown := 0
	for _, threads := range []int{1, 2, 4} {
		shown += tiedRowsSeen(t, store, threads)
	}
	if shown == 0 {
		t.Errorf("control: ranked by (event_id, is_snapshot) alone, the rule before the tie-break, legion_reader reads no row of PT on 1, 2 or 4 threads, so the check cannot fail")
	}
	t.Logf("control: ranked by (event_id, is_snapshot) alone, legion_reader reads %d rows of PT over 1, 2 and 4 threads", shown)
}

// recordUnder is publish, a dispatch-outbox publish, stored on subject: the outbox's envelope of
// its event, on a subject the outbox would not choose.
func recordUnder(t *testing.T, subject string, publish telemetrytest.Publish) telemetrytest.Publish {
	t.Helper()
	messages, err := publish.Messages()
	if err != nil || len(messages) != 1 {
		t.Fatalf("the outbox's envelope of the publish to store on %s: %d messages, %v", subject, len(messages), err)
	}
	return telemetrytest.Publish{Route: "stored", Subject: subject, Body: messages[0].Data}
}

// A Dispatch row of no project carries its owner and parties as Dispatch's own rows of no project
// do (graphstore.AuthorOf, graph_nodes.parties): the writer the event records, a person by their
// login as Dispatch folds it (person:<login>), a session by its id (session:<id>), and a personal
// token with no session by the person it belongs to; its parties are that writer alone. A writer
// that names nobody, the deployment's shared token ({}) or a system actor, leaves both empty, and
// so does the writer of a row of a project, whose project_key says who may read it. A record's
// subject names a project (notifications.dispatch.record.<PROJECT>.<KEY>.<type>), so the record of
// no project here is one whose event names none under a subject that names one: the store reads a
// row's project from its event. The rows of a project are the check's control: written by a person
// or a session, they hold no owner, so the check tells a filled column from an empty one.
func dispatchRowOwnerAndParties(t *testing.T, store *telemetrytest.Store) {
	carol := "Carol@Example.com"
	issue := map[string]any{"changed": []string{"status"}, "status": "in_progress"}
	cases := []struct {
		publish        telemetrytest.Publish
		table, want    string
		id             int
		writer, reason string
	}{
		{dispatchEventOfNoProject(t, 9701, "LEGACY-1", "issue.updated", issue, model.Actor{Kind: "user", ID: " Olga@Example.com"}),
			"dispatch_events", "owner=person:olga@example.com parties=person:olga@example.com", 9701, "a person", "their login, folded"},
		{dispatchEventOfNoProject(t, 9702, "LEGACY-2", "issue.updated", issue, model.Actor{Kind: "session", ID: "ses_no_project"}),
			"dispatch_events", "owner=session:ses_no_project parties=session:ses_no_project", 9702, "a session", "its id"},
		{dispatchEventOfNoProject(t, 9703, "LEGACY-3", "issue.updated", issue, model.Actor{Kind: "token", Owner: &carol}),
			"dispatch_events", "owner=person:carol@example.com parties=person:carol@example.com", 9703, "a personal token", "the person it belongs to"},
		{dispatchEventOfNoProject(t, 9704, "LEGACY-4", "issue.updated", issue, model.Actor{}),
			"dispatch_events", "owner= parties=", 9704, "the shared token", "nobody"},
		{dispatchEventOfNoProject(t, 9705, "LEGACY-5", "issue.updated", issue, model.Actor{Kind: "system", ID: "owner-fallback"}),
			"dispatch_events", "owner= parties=", 9705, "a system actor", "nobody"},
		{dispatchEventBy(t, 9706, "PB", "PB-1", "issue.updated", issue, model.Actor{Kind: "user", ID: "olga@example.com"}),
			"dispatch_events", "owner= parties=", 9706, "a person, on a row of a project", "its project"},
		{recordUnder(t, "notifications.dispatch.record.NOPROJECT.LEGACY-6.step.recorded",
			dispatchRecordBy(t, 9707, "", "LEGACY-6", model.Actor{Kind: "session", ID: "ses_record"})),
			"dispatch_records", "owner=session:ses_record parties=session:ses_record", 9707, "a session's record of no project", "its id"},
		{dispatchRecordBy(t, 9708, "PB", "PB-1", model.Actor{Kind: "session", ID: "ses_record"}),
			"dispatch_records", "owner= parties=", 9708, "a session's record of a project", "its project"},
	}
	for _, each := range cases {
		telemetrytest.Direct(t, store, each.publish)
	}
	store.Settle(t)
	for _, each := range cases {
		got := store.Query(t, telemetrytest.Admin, fmt.Sprintf("SELECT format('owner={} parties={}', owner, arrayStringConcat(parties, ',')) FROM events.%s WHERE event_id = %d LIMIT 1", each.table, each.id))
		if got != each.want {
			t.Errorf("events.%s's row of event %d, written by %s, holds owner and parties %q, want %q (%s)", each.table, each.id, each.writer, got, each.want, each.reason)
			continue
		}
		t.Logf("events.%s's row of event %d, written by %s: owner and parties %q", each.table, each.id, each.writer, got)
	}
}

// laneViews are the typed tables whose rows can name a project, each with the view legion_reader
// reads it through and the lane of bus_freshness its rows count in. GitHub's and the CI lane's rows
// name no project; their views keep a row by its repository (repositoryViews).
var laneViews = []struct{ table, view, lane string }{
	{"legion_state_events", "legion_state_events_public", "legion"},
	{"legion_worker_events", "legion_worker_events_public", "legion"},
	{"envoy_delivery_ends", "envoy_delivery_ends_public", "envoy"},
}

// laneMessages are one message of each lane of laneViews naming project, a project of "" naming
// none, as the rows of events.bus_in the reader inserts, in JSONEachRow.
func laneMessages(t *testing.T, project string) string {
	t.Helper()
	tag := cmp.Or(project, "none")
	encode := func(value any) string {
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	at := "2026-12-18T00:00:00Z"
	rows := []map[string]string{
		{"subject": "notifications.legion.lane.state", "body": encode(map[string]any{
			"event_id": "state-" + tag, "source": "legion", "dedupe_key": "legion-outbox:state-" + tag,
			"payload": encode(map[string]any{"project": project, "stateId": "store-" + tag, "run": "run-1", "firstSeq": 1, "seq": 1, "at": at,
				"more": false, "events": []any{map[string]any{"seq": 1, "kind": "change", "issue": "LANE-1"}}}),
		})},
		{"subject": "notifications.legion.lane.worker", "body": encode(map[string]any{
			"event_id": "worker-" + tag, "source": "legion", "dedupe_key": "legion-outbox:worker-" + tag,
			"payload": encode(map[string]any{"project": project, "run": "run-1", "at": at,
				"events": []any{map[string]any{"kind": "launch", "issue": "LANE-1", "role": "builder", "session": "ses_lane_" + tag}}}),
		})},
		{"subject": "notifications.envoy.refused_message_end.ses_lane", "body": encode(map[string]any{
			"session_id": "ses_lane_" + tag, "stream_id": "ENVOY_NOTIFICATIONS", "stream_seq": 7, "end": "done", "classes": []string{},
			"project": project,
		})},
	}
	var lines strings.Builder
	for _, row := range rows {
		row["stream"] = "ENVOY_NOTIFICATIONS"
		lines.WriteString(encode(row))
		lines.WriteByte('\n')
	}
	return lines.String()
}

// projectsIn is the projects the rows of events.<table> name as login reads them, the empty
// string standing for a row of no project.
func projectsIn(t *testing.T, store *telemetrytest.Store, login eventstoreaccess.Login, table string) string {
	t.Helper()
	return store.Query(t, login, "SELECT arraySort(groupUniqArray(project_key)) FROM events."+table)
}

// freshRows is how many rows bus_freshness counts for lane, as legion_reader reads it.
func freshRows(t *testing.T, store *telemetrytest.Store, lane string) int {
	t.Helper()
	answer := store.Query(t, telemetrytest.Reader, "SELECT sum(row_count) FROM events.bus_freshness WHERE stream = 'ENVOY_NOTIFICATIONS' AND lane = '"+lane+"'")
	rows, err := strconv.Atoi(answer)
	if err != nil {
		t.Fatalf("legion_reader's count of lane %s in events.bus_freshness answered %q", lane, answer)
	}
	return rows
}

// laneRows is how many rows the tables of lane hold of projects.
func laneRows(t *testing.T, store *telemetrytest.Store, lane, projects string) int {
	t.Helper()
	rows := 0
	for _, each := range laneViews {
		if each.lane == lane {
			rows += count(t, store, "SELECT count() FROM events."+each.table+" WHERE project_key IN ("+projects+")")
		}
	}
	return rows
}

// legion_reader reads each lane whose rows can name a project only through its view (laneViews),
// which keeps a row of a project marked public (PB) and a row of no project, and no row of a
// private project (PV) or of a project the store holds no visibility of (PU); it is refused the
// table itself. bus_freshness counts each lane's rows by the same rule. Each table holds one row of
// each of PB, PV, PU and no project, inserted as the reader inserts. Controls: each lane's view
// made its table, with no filter, shows legion_reader PV's row, and bus_freshness, which counts
// what the views keep, then counts every row of the lane.
func TestLegionReaderReadsNoLaneRowOfAProjectNotMarkedPublic(t *testing.T) {
	store := migratedStore(t)
	ctx := t.Context()
	if err := telemetry.StoreSnapshot(ctx, store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PB", Visibility: model.ProjectPublic, EventID: 1}, {Project: "PV", Visibility: model.ProjectPrivate, EventID: 1},
	}); err != nil {
		t.Fatalf("mark PB public and PV private: %v", err)
	}
	insert := "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"
	for _, project := range []string{"PB", "PV", "PU", ""} {
		insert += laneMessages(t, project)
	}
	if err := store.Client(telemetrytest.Connect).Exec(ctx, insert); err != nil {
		t.Fatalf("insert each lane's rows as the reader: %v", err)
	}
	reader := store.Client(telemetrytest.Reader)
	for _, lane := range laneViews {
		if stored := projectsIn(t, store, telemetrytest.Admin, lane.table); stored != "['','PB','PU','PV']" {
			t.Fatalf("events.%s holds rows of %s, want a row of each of '', PB, PU and PV, so a view's want of a row is its filter's doing", lane.table, stored)
		}
		if _, err := reader.Query(ctx, "SELECT count() FROM events."+lane.table); !eventstoreaccess.IsCode(err, accessDenied) {
			t.Errorf("legion_reader reading events.%s = %v, want ACCESS_DENIED", lane.table, err)
		}
		if seen := projectsIn(t, store, telemetrytest.Reader, lane.view); seen != "['','PB']" {
			t.Errorf("legion_reader reads rows of %s in events.%s, want of '' and PB alone", seen, lane.view)
		}
	}
	for _, lane := range []string{"legion", "envoy"} {
		if fresh, want := freshRows(t, store, lane), laneRows(t, store, lane, "'', 'PB'"); fresh != want || want == 0 {
			t.Errorf("events.bus_freshness counts %d rows for lane %s, want %d, its rows of PB and of no project", fresh, lane, want)
		}
	}

	admin := store.Client(telemetrytest.Admin)
	for _, lane := range laneViews {
		if err := admin.Exec(ctx, "CREATE OR REPLACE VIEW events."+lane.view+" DEFINER = CURRENT_USER SQL SECURITY DEFINER AS SELECT * FROM events."+lane.table); err != nil {
			t.Fatalf("control: events.%s without its filter: %v", lane.view, err)
		}
		if seen := projectsIn(t, store, telemetrytest.Reader, lane.view); !strings.Contains(seen, "'PV'") {
			t.Errorf("control: events.%s without its filter shows legion_reader rows of %s, none of PV, so the check cannot fail", lane.view, seen)
		} else {
			t.Logf("control: events.%s without its filter shows legion_reader rows of %s", lane.view, seen)
		}
	}
	for _, lane := range []string{"legion", "envoy"} {
		if fresh, want := freshRows(t, store, lane), laneRows(t, store, lane, "'', 'PB', 'PU', 'PV'"); fresh != want {
			t.Errorf("control: with the views unfiltered, events.bus_freshness counts %d rows for lane %s, not %d, every row of it, so the check cannot fail", fresh, lane, want)
		}
	}
}

// repositoryViews are the views legion_reader reads GitHub's and the CI lane's tables through,
// which keep a row by its repository (cmd/dispatch's
// TestLegionReaderReadsNoGitHubOrCIRowOfAPrivateProjectsRepository).
var repositoryViews = []string{"github_deliveries_public", "ci_jobs_public", "ci_runs_public", "ci_markers_public"}
