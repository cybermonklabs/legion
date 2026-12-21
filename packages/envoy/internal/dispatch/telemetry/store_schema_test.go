package telemetry_test

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The runner records when it applied each version: every row of events.legion_schema_versions
// holds an applied_at from the run, never the epoch a column with no default reads (1970-01-01),
// which is what a version table made with no default held.
func TestTheRunnerRecordsWhenItAppliedEachVersion(t *testing.T) {
	store := telemetrytest.Start(t, telemetrytest.EnvOptions())
	began := store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC')")
	applied := store.Migrate(t)
	if len(applied) == 0 {
		t.Fatal("the run applied no version, so there is no applied_at to read")
	}
	if recorded := count(t, store, "SELECT count() FROM events.legion_schema_versions FINAL"); recorded != len(applied) {
		t.Fatalf("events.legion_schema_versions holds %d versions, want the %d the run applied", recorded, len(applied))
	}
	before := store.Query(t, telemetrytest.Admin, "SELECT min(applied_at) FROM events.legion_schema_versions FINAL")
	if early := count(t, store, "SELECT count() FROM events.legion_schema_versions FINAL WHERE applied_at < toDateTime64('"+began+"', 3, 'UTC')"); early != 0 {
		t.Errorf("%d of %d versions record an applied_at before the run began at %s (the earliest is %s): applied_at takes no time from the insert", early, len(applied), began, before)
	}
}

// ciReadDeadline bounds the wait for the reader to read a CI stream that appeared after it started.
// The reader's CI input fails its connect while the durable clickhouse-ci does not exist, and tries
// again at a pause that doubles from 100 ms to at most 1 s (reader/redpanda-connect.yaml's header:
// benthos v4.86.0 internal/component/input/async_reader.go lines 50-53), so three minutes is a
// reader that does not try again.
const ciReadDeadline = 3 * time.Minute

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
// every migration applies, the reader runs and stores the notification lane's rows, and its log
// shows its CI input's connect failing, again and again; once the stream and the durable appear,
// the reader reads the CI lane with no restart, and its CI input fails no more. ClickHouse, which
// reads no NATS, counts no NATS error. Controls: the CI case's rows are none before the stream
// exists, so the check reads rows the new stream brought; and a query the test makes fail shows in
// system.errors, so the read of it sees errors.
func TestTheMigrationsApplyBeforeTheCIStreamExists(t *testing.T) {
	options := telemetrytest.EnvOptions()
	options.WithoutCI = true
	store := telemetrytest.Start(t, options)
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
	testwait.Span(t, 5*time.Second, "the reader's CI input retries its connect in Redpanda Connect's own process, at least once a second while it fails, and no state of this test reaches that loop: five seconds with no new failed connect in its log is the proof it stopped")
	log := store.ReaderLog(t)
	if later := ciConnectFailures(log); later != after {
		t.Errorf("the reader's CI input failed %d more connects in the 5 s after it read the stream, want none", later-after)
	}
	for line := range strings.Lines(log) {
		if strings.Contains(line, readerConnectFailure) && strings.Contains(line, "clickhouse_ci") {
			t.Logf("a failed connect of the CI input, as the reader logs it: %s", strings.TrimSpace(line))
			break
		}
	}
	t.Logf("the reader logged %d failed connects of its CI input while the stream was absent and %d in all, and read the CI stream %s after it appeared, with no restart", absent, after, read.Round(time.Millisecond))
	admin := store.Client(telemetrytest.Admin)
	if _, err := admin.Query(t.Context(), "SELECT throwIf(1, 'the control of system.errors')"); err == nil {
		t.Fatal("control: a throwIf(1) answered")
	}
	if thrown := count(t, store, "SELECT count() FROM system.errors WHERE name = 'FUNCTION_THROW_IF_VALUE_IS_NON_ZERO' AND value > 0"); thrown == 0 {
		t.Fatalf("control: system.errors does not count the throwIf the test made fail, so the read of it sees no error")
	}
	if nats := store.Query(t, telemetrytest.Admin, "SELECT groupArray(name || ' ' || toString(value)) FROM system.errors WHERE name ILIKE '%NATS%' AND value > 0"); nats != "[]" {
		t.Errorf("ClickHouse counts NATS errors %s, and it reads no NATS", nats)
	}
}

// Two runners that start at once each apply a version once between them while they hold the key:
// the server finished one insert into events.legion_schema_versions for each version
// (system.query_log). The count is of inserts, not of rows, since a Replicated table keeps one of
// two inserts identical byte for byte and a merge keeps one row of two for a version. Control: two
// runners that read the recorded versions before either applies one, as runners that held no key
// would, each apply every version, and the server finished two inserts for each.
func TestTwoRunnersApplyEachVersionOnceUnderTheKey(t *testing.T) {
	store := telemetrytest.Start(t, telemetrytest.EnvOptions())
	var key sync.Mutex
	held := func(ctx context.Context, fn func(context.Context) error) error {
		key.Lock()
		defer key.Unlock()
		return fn(ctx)
	}
	since := store.Query(t, telemetrytest.Admin, "SELECT now64(6)")
	versions := runTwo(t, store.Client(telemetrytest.Schema), held)
	if inserts := versionInserts(t, store, since); inserts != versions {
		t.Errorf("two runners under the key made %d inserts of a version for %d versions, want one each", inserts, versions)
	}

	control := telemetrytest.Start(t, telemetrytest.EnvOptions())
	barrier := newReadBarrier(t, control.URL, 2)
	unheld := func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }
	since = control.Query(t, telemetrytest.Admin, "SELECT now64(6)")
	runTwo(t, telemetry.NewClient(barrier, telemetrytest.Schema), unheld)
	if inserts := versionInserts(t, control, since); inserts != 2*versions {
		t.Errorf("control: two runners that both read before either applied made %d inserts of a version for %d versions, want two each", inserts, versions)
	}
}

// versionInserts is how many inserts into events.legion_schema_versions the store's server
// finished from since on, after it writes its query log out.
func versionInserts(t *testing.T, store *telemetrytest.Store, since string) int {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	return count(t, store, "SELECT count() FROM system.query_log WHERE type = 'QueryFinish' AND query_kind = 'Insert' AND has(tables, 'events.legion_schema_versions') AND event_time_microseconds >= toDateTime64('"+since+"', 6)")
}

// runTwo runs two runners at once with lock and answers how many versions the set holds, failing
// t on either runner's error.
func runTwo(t *testing.T, client *telemetry.Client, lock telemetry.Lock) int {
	t.Helper()
	var wait sync.WaitGroup
	results := make([][]int, 2)
	errs := make([]error, 2)
	for runner := range 2 {
		wait.Go(func() {
			results[runner], errs[runner] = telemetry.Migrate(t.Context(), client, lock)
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

// newReadBarrier is a proxy in front of the ClickHouse at target that holds every statement after
// a read of the recorded versions until runners runners have each made that read, so each runner
// reads the versions before any runner applies one. It answers the proxy's URL.
func newReadBarrier(t *testing.T, target string, runners int) string {
	t.Helper()
	upstream, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	var (
		mu    sync.Mutex
		reads int
		ready = make(chan struct{})
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		statement := string(body)
		r.Body = io.NopCloser(strings.NewReader(statement))
		r.ContentLength = int64(len(statement))
		switch statement {
		case telemetry.ReadRecordedStatement:
			mu.Lock()
			reads++
			if reads == runners {
				close(ready)
			}
			mu.Unlock()
		case telemetry.VersionTableDDL:
		default:
			<-ready
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// readerWithheld are the tables legion_reader may not read: the raw rows, which hold every
// project's; every typed table but the version table, which it reads only through the views that
// leave a private project's rows out (laneViews, repositoryViews, dispatch_events_public,
// dispatch_records_public, bus_freshness, and the GitHub use views github_use_hourly,
// github_refused_hourly, github_quota and github_holds); each project's visibility; the sets of
// public projects and private repositories those views read; and the timeline's tables and views,
// each view of which it reads through its public view. events.github_rate's malformed count,
// events.github_rate_malformed, names no project, and legion_reader reads it.
var readerWithheld = slices.Concat([]string{"bus", "bus_in", "dispatch_events", "dispatch_events_history", "dispatch_events_all", "dispatch_events_for_issue", "dispatch_records", "project_visibility", "project_visibility_ranked", "public_projects",
	"private_repositories", "legion_state_events", "legion_worker_events", "github_deliveries", "envoy_delivery_ends",
	"ci_jobs", "ci_runs", "ci_markers", "github_rate", "github_rate_hour_cells", "github_rate_stream_hours", "github_rate_stream_days",
	"github_rate_hour_callers", "github_rate_listed_callers", "github_rate_holds", "github_rate_readings",
	"issue_facts", "pull_request_credit_events", "pull_request_credits", "project_default_assignees",
	"pull_request_facts", "pull_request_deliveries", "timeline_changes", "issue_timeline_rows",
	"pull_request_head_events", "ci_jobs_by_head", "ci_runs_by_head", "issue_ci_summary"}, timelineViews)

// timelineViews have a public view, <name>_public, that legion_reader reads.
var timelineViews = []string{"issue_lives", "issue_state_spans", "issue_pull_requests", "person_waits", "stage_visits",
	"issue_intervals", "issue_timeline", "issue_events", "issues_finished", "stage_stats", "issue_type_summaries",
	"pull_request_heads", "issue_ci_jobs", "issue_ci_runs", "issue_ci_waits", "issue_ci_totals"}

// sampleValues stand for a parameterized view's parameter, by its type: a read of the view with
// them reads no issue, as no project is named NONE.
var sampleValues = map[string]string{"String": "'NONE-%'", "DateTime64(3, 'UTC')": "'2026-01-01 00:00:00'"}

// sampleArguments gives each parameterized view of the store the argument list a read of it takes,
// with a sample value (sampleValues) for each parameter system.tables lists for it
// (parameterized_view_parameters); a table that takes none is not in the map. A view with a
// parameter of a type no sample stands for is a problem, and is not in the map, so a test that
// reads every table reports it rather than leave it unread.
func sampleArguments(t *testing.T, store *telemetrytest.Store) (map[string]string, []string) {
	t.Helper()
	answer := store.Query(t, telemetrytest.Admin, "SELECT name, p.1, p.2 FROM system.tables ARRAY JOIN parameterized_view_parameters AS p WHERE database = 'events' ORDER BY name")
	unescape := strings.NewReplacer(`\\`, `\`, `\'`, `'`)
	parameters, unread := map[string][]string{}, map[string]bool{}
	var problems []string
	for line := range strings.Lines(answer) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(fields) != 3 {
			continue
		}
		kind := unescape.Replace(fields[2])
		value, ok := sampleValues[kind]
		if !ok {
			problems = append(problems, fmt.Sprintf("events.%s takes %s of type %s, for which no sample value stands, so no test reads it", fields[0], fields[1], kind))
			unread[fields[0]] = true
			continue
		}
		parameters[fields[0]] = append(parameters[fields[0]], fields[1]+" = "+value)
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
// unread: the control is a view of the test's own with such a parameter. legion_dispatch_reader
// reads under Dispatch's read limits, which a query can lower, cannot raise, and cannot take away
// by setting one to 0, which ClickHouse reads as no limit; a read past a limit fails, and no query
// of it runs on more than 2 threads. Each limit's control is the same query as legion_reader, which
// runs under no such limit and answers it. Both roles carry the join setting
// (query_plan_join_swap_table = 0) with no setting on the query; its control is the admin login.
func TestTheReaderRolesReadTheStoreUnderTheirLimits(t *testing.T) {
	store := migratedStore(t)
	tables := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT name FROM system.tables WHERE database = 'events' AND engine != 'MaterializedView' ORDER BY name"))
	made := slices.Concat([]string{"dispatch_events_public", "dispatch_events_for_issue_public", "dispatch_records_public", "bus_freshness", "legion_schema_versions", "github_rate_malformed"},
		readerWithheld, slices.Collect(maps.Keys(telemetrytest.TypedTables)))
	for _, lane := range laneViews {
		made = append(made, lane.view)
	}
	made = append(made, repositoryViews...)
	for _, view := range timelineViews {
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
		store.Query(t, telemetrytest.DispatchReader, read)
		if !slices.Contains(readerWithheld, table) {
			store.Query(t, telemetrytest.Reader, read)
			continue
		}
		if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), read); !telemetry.IsCode(err, accessDenied) {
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
	// Both roles keep each join's right side as a view writes it, from the role, with no setting
	// on the query (the timeline migration's ALTER ROLE, which kept the limits above). The control
	// is the admin login, which holds neither role and reads ClickHouse's default.
	const swap = "SELECT getSetting('query_plan_join_swap_table')"
	for _, login := range []telemetry.Login{telemetrytest.DispatchReader, telemetrytest.Reader} {
		if got := store.Query(t, login, swap); got != "false" {
			t.Errorf("%s reads with query_plan_join_swap_table %q, want false from its role", login.User, got)
		}
	}
	if got := store.Query(t, telemetrytest.Admin, swap); got != "auto" {
		t.Errorf("control: the admin login, of no reader role, reads with query_plan_join_swap_table %q, want ClickHouse's default auto", got)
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
		if _, err := store.Client(telemetrytest.DispatchReader).Query(t.Context(), row.query); !telemetry.IsCode(err, row.code) {
			t.Errorf("legion_dispatch_reader: %s = %v, want exception %d", row.what, err, row.code)
		}
		if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), row.query); err != nil {
			t.Errorf("control: legion_reader: %s = %v, want an answer", row.what, err)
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
	} else if !telemetry.IsCode(err, constraintViolation) {
		t.Errorf("legion_dispatch_reader setting max_threads to 0 = %v, want exception %d or an answer of at most 2 threads", err, constraintViolation)
	}
}

// The schema login holds no CREATE SETTINGS PROFILE, and the migrations apply as it
// (migratedStore): Dispatch's read limits are the role legion_dispatch_reader's own settings,
// which TestTheReaderRolesReadTheStoreUnderTheirLimits reads, and no settings profile holds them.
// On ClickHouse 26.8 that grant alone would let a leaked schema password make a profile of
// readonly = 1 TO ALL, which makes every login read-only, is kept in Keeper, and the default user
// cannot drop; the login is refused a profile of its own. Control: the profile path restored, a
// migration that makes the profile and a schema login that holds the grant, fails each check here,
// and the migration alone, under the login's grants, fails to apply.
func TestTheSchemaLoginHoldsNoSettingsProfileGrant(t *testing.T) {
	store := migratedStore(t)
	if grants := store.Query(t, telemetrytest.Admin, "SHOW GRANTS FOR "+telemetrytest.Schema.User); strings.Contains(grants, "SETTINGS PROFILE") {
		t.Errorf("legion_schema holds %q, which names CREATE SETTINGS PROFILE: the migrations need no settings profile", grants)
	}
	if profiles := store.Query(t, telemetrytest.Admin, "SELECT count() FROM system.settings_profiles WHERE name = 'legion_dispatch_reader'"); profiles != "0" {
		t.Errorf("the migrations made %s settings profiles named legion_dispatch_reader, want none: the limits are the role's own settings", profiles)
	}
	t.Cleanup(func() {
		if err := store.Client(telemetrytest.Admin).Exec(context.Background(), "DROP SETTINGS PROFILE IF EXISTS legion_schema_probe"); err != nil {
			t.Errorf("drop the probe's settings profile: %v", err)
		}
	})
	if err := store.Client(telemetrytest.Schema).Exec(t.Context(), "CREATE SETTINGS PROFILE legion_schema_probe SETTINGS readonly = 1"); !telemetry.IsCode(err, accessDenied) {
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

// ClickHouse's exception codes the limits answer with.
const (
	accessDenied        = 497
	tooManyRows         = 396
	tooManyBytes        = 307
	constraintViolation = 452
)

// TestTheReferencePageListsEveryColumn holds REFERENCE.md to the store the migrations make: each
// table of events, but the materialized views, has a section, and each of its columns a row with
// the column's type as ClickHouse reports it; and the page names no table or column the store
// lacks. system.columns lists no column of a parameterized view, so storeColumns reads each such
// view's columns with DESCRIBE over a sample value for each parameter, and a table of which it
// reads no column fails the test. TestTheReferencePageCheckFindsAColumnThePageLacks is the page
// check's control; a view of the test's own whose parameter no sample stands for is the column
// read's, which must report that view.
func TestTheReferencePageListsEveryColumn(t *testing.T) {
	store := migratedStore(t)
	columns, problems := storeColumns(t, store)
	for _, problem := range problems {
		t.Error(problem)
	}
	page, err := os.ReadFile("REFERENCE.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range referenceProblems(columns, string(page)) {
		t.Error(problem)
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "CREATE VIEW events.reference_control AS SELECT {n:UInt8} AS n"); err != nil {
		t.Fatalf("control: make a view of a parameter no sample stands for: %v", err)
	}
	// The view's parameter has no sample, so the read reports it, and reads none of its columns, so
	// the page check would not see it: both must be problems, or the view goes unchecked.
	_, problems = storeColumns(t, store)
	for _, want := range []string{"events.reference_control takes n of type UInt8", "the check read no column of events.reference_control"} {
		if !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, want) }) {
			t.Errorf("control: the column read's problems %q lack %q, so the test would leave the view unchecked", problems, want)
		}
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "DROP VIEW events.reference_control"); err != nil {
		t.Fatalf("control: drop events.reference_control: %v", err)
	}
}

// storeColumns is each table's column types, as system.columns lists them, and for a
// parameterized view as DESCRIBE answers a read of it with sample arguments (sampleArguments). Its
// problems name each parameter no sample stands for and each table of which it read no column.
func storeColumns(t *testing.T, store *telemetrytest.Store) (map[string]map[string]string, []string) {
	t.Helper()
	columns := columnsOf(store.Query(t, telemetrytest.Admin, "SELECT table, name, type FROM system.columns WHERE database = 'events' AND table IN (SELECT name FROM system.tables WHERE database = 'events' AND engine != 'MaterializedView') ORDER BY table, position"))
	arguments, problems := sampleArguments(t, store)
	for view, list := range arguments {
		var described strings.Builder
		for line := range strings.Lines(store.Query(t, telemetrytest.Admin, "DESCRIBE TABLE events."+view+list)) {
			fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
			if len(fields) >= 2 {
				fmt.Fprintf(&described, "%s\t%s\t%s\n", view, fields[0], fields[1])
			}
		}
		maps.Copy(columns, columnsOf(described.String()))
	}
	for _, table := range strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT name FROM system.tables WHERE database = 'events' AND engine != 'MaterializedView' ORDER BY name")) {
		if len(columns[table]) == 0 {
			problems = append(problems, "the check read no column of events."+table)
		}
	}
	return columns, problems
}

// The reference check finds a column a table has and the page lacks, a column the page lists and
// the table lacks, and a type the page gives wrong.
func TestTheReferencePageCheckFindsAColumnThePageLacks(t *testing.T) {
	t.Parallel()
	page := "### events.bus\n\n| Column | Type | Meaning |\n| --- | --- | --- |\n| `stream` | `LowCardinality(String)` | The stream. |\n| `gone` | `String` | Nothing. |\n| `body` | `UInt8` | The body. |\n"
	problems := referenceProblems(columnsOf("bus\tstream\tLowCardinality(String)\nbus\tsubject\tString\nbus\tbody\tString"), page)
	for _, want := range []string{"events.bus.subject", "events.bus.gone", "events.bus.body"} {
		if !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, want) }) {
			t.Errorf("the check over a page that misdescribes %s found only %q", want, problems)
		}
	}
	if problems := referenceProblems(columnsOf("bus\tstream\tLowCardinality(String)"), "### events.bus\n\n| `stream` | `LowCardinality(String)` | The stream. |\n"); len(problems) > 0 {
		t.Errorf("the check over a page that matches found %q", problems)
	}
}

// columnsOf reads system.columns' answer, table, column and type a line in TabSeparated, which
// writes a type's quote as \', into each table's column types.
func columnsOf(answer string) map[string]map[string]string {
	unescape := strings.NewReplacer(`\\`, `\`, `\'`, `'`, `\t`, "\t", `\n`, "\n")
	tables := map[string]map[string]string{}
	for line := range strings.Lines(answer) {
		fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t")
		if len(fields) != 3 {
			continue
		}
		if tables[fields[0]] == nil {
			tables[fields[0]] = map[string]string{}
		}
		tables[fields[0]][fields[1]] = unescape.Replace(fields[2])
	}
	return tables
}

var (
	referenceSection = regexp.MustCompile(`^### events\.(\w+)$`)
	referenceRow     = regexp.MustCompile("^\\| `(\\w+)` \\| `([^`]+)` \\| .+ \\|$")
)

// referenceProblems compares the page's sections and rows with tables, both ways.
func referenceProblems(tables map[string]map[string]string, page string) []string {
	described := map[string]map[string]string{}
	section := ""
	for line := range strings.Lines(page) {
		line = strings.TrimSuffix(line, "\n")
		if match := referenceSection.FindStringSubmatch(line); match != nil {
			section = match[1]
			described[section] = map[string]string{}
			continue
		}
		if match := referenceRow.FindStringSubmatch(line); match != nil && section != "" {
			described[section][match[1]] = match[2]
		}
	}
	var problems []string
	for table, columns := range tables {
		for column, kind := range columns {
			switch got, ok := described[table][column]; {
			case !ok:
				problems = append(problems, "REFERENCE.md does not describe events."+table+"."+column+" ("+kind+")")
			case got != kind:
				problems = append(problems, "REFERENCE.md gives events."+table+"."+column+" the type "+got+"; ClickHouse reports "+kind)
			}
		}
	}
	for table, columns := range described {
		for column := range columns {
			if _, ok := tables[table][column]; !ok {
				problems = append(problems, "REFERENCE.md describes events."+table+"."+column+", which the store does not hold")
			}
		}
	}
	slices.Sort(problems)
	return problems
}

// dispatchEvent is a row of Dispatch's event log as the outbox's route publishes it
// (telemetrytest.Publish's dispatch-outbox), of project on issue, or on the project where issue is
// empty; a project of "" is an issue event of no project, on its legacy subject alone. A session
// wrote it (dispatchEventBy names the writer).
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

// dispatchRecord is a step.recorded of project's issue as Dispatch publishes a record, the outbox's
// envelope (outbox.Envelope) on notifications.dispatch.record.<PROJECT>.<KEY>.step.recorded alone,
// written by the project's daemon (dispatchRecordBy names the writer).
func dispatchRecord(t *testing.T, id int64, project, issue string) telemetrytest.Publish {
	t.Helper()
	return dispatchRecordBy(t, id, project, issue, model.Actor{Kind: "session", ID: "legion-daemon:" + project})
}

// dispatchRecordBy is dispatchRecord written by actor.
func dispatchRecordBy(t *testing.T, id int64, project, issue string, actor model.Actor) telemetrytest.Publish {
	t.Helper()
	item, err := outbox.Envelope(model.Event{ID: id, IssueKey: &issue, Project: project, Type: "step.recorded",
		Actor: actor, CreatedAt: time.Now().UTC(),
		Payload: map[string]any{"issue": issue, "role": "tester", "step": 1}}, "")
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	return telemetrytest.Publish{Route: "stored", Subject: "notifications.dispatch.record." + project + "." + issue + ".step.recorded", Body: body}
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
// an issue event and a record, and an issue event of no project is published, each through the
// outbox's route. Each reaches events.bus and its typed table; legion_reader reads PB's event and
// record in the public views and reads nothing of PV and nothing of the row of no project there;
// and events.bus_freshness counts, for the dispatch lane, PB's rows alone, with PB's newest
// written_at, though PV's rows were written later. Control: dispatch_events_public rewritten
// without its visibility filter shows legion_reader PV's rows, so the private check can fail.
func TestAPrivateProjectsRowsReachNoViewLegionReaderReads(t *testing.T) {
	store := migratedStore(t)
	issue := map[string]any{"changed": []string{"status"}, "status": "in_progress"}
	for _, publish := range []telemetrytest.Publish{
		dispatchEvent(t, 9100, "PB", "", "project.access_changed", model.ProjectAccessEventPayload{Project: "PB", Change: model.AccessVisibilityChanged, Visibility: model.ProjectPublic}),
		dispatchEvent(t, 9101, "PB", "PB-1", "issue.updated", issue),
		dispatchRecord(t, 9102, "PB", "PB-1"),
	} {
		telemetrytest.Direct(t, store, publish)
	}
	store.Settle(t)
	for _, publish := range []telemetrytest.Publish{
		dispatchEvent(t, 9201, "PV", "", "project.access_changed", model.ProjectAccessEventPayload{Project: "PV", Change: model.AccessVisibilityChanged, Visibility: model.ProjectPrivate}),
		dispatchEvent(t, 9202, "PV", "PV-1", "issue.updated", issue),
		dispatchRecord(t, 9203, "PV", "PV-1"),
		dispatchEvent(t, 9301, "", "LEGACY-1", "issue.updated", issue),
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

	// The freshness of the dispatch lane, as legion_reader reads it, is PB's rows alone.
	freshness := store.Query(t, telemetrytest.Reader, "SELECT sum(row_count), toString(max(newest_written_at)) FROM events.bus_freshness WHERE stream = 'ENVOY_NOTIFICATIONS' AND lane = 'dispatch'")
	public := store.Query(t, telemetrytest.Admin, "SELECT count(), toString(max(written_at)) FROM (SELECT written_at FROM events.dispatch_events WHERE project_key = 'PB' UNION ALL SELECT written_at FROM events.dispatch_records WHERE project_key = 'PB')")
	if freshness != public || strings.HasPrefix(freshness, "0\t") {
		t.Errorf("events.bus_freshness gives the dispatch lane %q (rows, newest written_at), want PB's rows alone, %q", freshness, public)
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

// busInRows are the messages of every case of testdata/one-record and one refused_message_end,
// which no case publishes yet, as rows of events.bus_in in JSONEachRow, and how many there are.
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
// bus made again must be. The sleep view on events.bus (Store.HoldAcks) still holds the reader's
// insert, and so its acknowledgement, until the stream delivers the message again, and that second
// delivery is a row too.
// Control: events.bus_in's view given a definer that may not insert into events.bus refuses the
// same insert (ACCESS_DENIED), so the definer's rights are what carry it.
func TestTheBusWriterReachesEveryTypedTableThroughBusIn(t *testing.T) {
	store := migratedStore(t)
	ctx := t.Context()
	writer := store.Client(telemetrytest.Connect)
	if answer, err := writer.Query(ctx, "SELECT count() FROM events.bus_in"); err != nil || strings.TrimSpace(answer) != "0" {
		t.Errorf("legion_bus_writer reading events.bus_in = %q, %v; want 0 rows", answer, err)
	}
	for _, table := range []string{"bus", "dispatch_events", "legion_state_events", "ci_jobs", "dispatch_events_public", "bus_freshness", "project_visibility", "legion_schema_versions"} {
		if _, err := writer.Query(ctx, "SELECT count() FROM events."+table); !telemetry.IsCode(err, accessDenied) {
			t.Errorf("legion_bus_writer reading events.%s = %v, want ACCESS_DENIED", table, err)
		}
	}
	if err := writer.Exec(ctx, "INSERT INTO events.bus (stream, subject, body) VALUES ('ENVOY_NOTIFICATIONS', 'notifications.legion.writer.state', '{}')"); !telemetry.IsCode(err, accessDenied) {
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
	telemetrytest.Direct(t, store, daemon.Publishes[0])
	// The durable delivers again 1 s after a delivery the reader has not acknowledged, and each
	// held insert takes 2.5 s, so three minutes with one copy is a hold that does not hold.
	waited := time.Now()
	copies := testwait.Until(t, "the stream's second delivery of "+subject+" inserted into events.bus, or three minutes", func() (int, bool) {
		found := count(t, store, "SELECT count() FROM events.bus WHERE subject = '"+subject+"' AND written_at >= toDateTime64('"+held+"', 3, 'UTC')")
		return found, found >= 2 || time.Since(waited) >= 3*time.Minute
	})
	release()
	if copies < 2 {
		t.Errorf("%s: one publish under the sleep view on events.bus was inserted %d times in 3 min, want the stream's second delivery inserted too: the view does not hold the reader's acknowledgement", subject, copies)
	} else {
		store.Settle(t)
		t.Logf("%s: one publish, held by the sleep view on events.bus, inserted %d times by the reader", subject, copies)
	}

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
	if err := writer.Exec(ctx, insert); !telemetry.IsCode(err, accessDenied) {
		t.Errorf("control: legion_bus_writer's insert through events.bus_in's view with a definer that may not insert into events.bus = %v, want ACCESS_DENIED", err)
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
	store := migratedStore(t)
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
	if rows := store.Query(t, telemetrytest.Admin, "SELECT groupArray((event_id, is_snapshot, visibility)) FROM (SELECT * FROM events.project_visibility WHERE project_key = 'PT' ORDER BY written_at)"); rows != "[(9601,0,'public'),(9601,1,'public'),(9601,1,'private')]" {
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

// recordUnder is publish sent on subject.
func recordUnder(subject string, publish telemetrytest.Publish) telemetrytest.Publish {
	publish.Subject = subject
	return publish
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
func TestADispatchRowOfNoProjectCarriesItsOwnerAndParties(t *testing.T) {
	store := migratedStore(t)
	carol := "Carol@Example.com"
	issue := map[string]any{"changed": []string{"status"}, "status": "in_progress"}
	cases := []struct {
		publish        telemetrytest.Publish
		table, want    string
		id             int
		writer, reason string
	}{
		{dispatchEventBy(t, 9701, "", "LEGACY-1", "issue.updated", issue, model.Actor{Kind: "user", ID: " Olga@Example.com"}),
			"dispatch_events", "owner=person:olga@example.com parties=person:olga@example.com", 9701, "a person", "their login, folded"},
		{dispatchEventBy(t, 9702, "", "LEGACY-2", "issue.updated", issue, model.Actor{Kind: "session", ID: "ses_no_project"}),
			"dispatch_events", "owner=session:ses_no_project parties=session:ses_no_project", 9702, "a session", "its id"},
		{dispatchEventBy(t, 9703, "", "LEGACY-3", "issue.updated", issue, model.Actor{Kind: "token", Owner: &carol}),
			"dispatch_events", "owner=person:carol@example.com parties=person:carol@example.com", 9703, "a personal token", "the person it belongs to"},
		{dispatchEventBy(t, 9704, "", "LEGACY-4", "issue.updated", issue, model.Actor{}),
			"dispatch_events", "owner= parties=", 9704, "the shared token", "nobody"},
		{dispatchEventBy(t, 9705, "", "LEGACY-5", "issue.updated", issue, model.Actor{Kind: "system", ID: "owner-fallback"}),
			"dispatch_events", "owner= parties=", 9705, "a system actor", "nobody"},
		{dispatchEventBy(t, 9706, "PB", "PB-1", "issue.updated", issue, model.Actor{Kind: "user", ID: "olga@example.com"}),
			"dispatch_events", "owner= parties=", 9706, "a person, on a row of a project", "its project"},
		{recordUnder("notifications.dispatch.record.NOPROJECT.LEGACY-6.step.recorded",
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
func projectsIn(t *testing.T, store *telemetrytest.Store, login telemetry.Login, table string) string {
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
		if _, err := reader.Query(ctx, "SELECT count() FROM events."+lane.table); !telemetry.IsCode(err, accessDenied) {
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

// A history row must never replace a live row of the same event ID, even when its sorting fields,
// subject, payload or write time differ. A private live row also suppresses a public history copy.
func TestDispatchHistoryViewPrefersLiveByEventID(t *testing.T) {
	store := migratedStore(t)
	schema := store.Client(telemetrytest.Schema)
	for _, statement := range []string{
		`INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, written_at)
		 VALUES ('PUB', 'public', 1, 1, toDateTime64('2026-01-01 00:00:00', 3, 'UTC')),
		        ('PRIV', 'private', 1, 1, toDateTime64('2026-01-01 00:00:00', 3, 'UTC'))`,
		`INSERT INTO events.dispatch_events_history VALUES
		 (7001, 'issue.updated', 'OTHER', 'OTHER-1', '', 'user', 'alice', toDateTime64('2026-01-01 00:00:00', 3, 'UTC'), '{"marker":"history"}', 'history-topic', 'OTHER', '', [], toDateTime64('2030-01-01 00:00:00', 3, 'UTC')),
		 (7002, 'issue.updated', 'PUB', 'PUB-2', '', 'user', 'alice', toDateTime64('2026-01-02 00:00:00', 3, 'UTC'), '{"marker":"history-only"}', 'history-only-topic', 'PUB', '', [], toDateTime64('2030-01-01 00:00:00', 3, 'UTC')),
		 (7003, 'issue.updated', 'PUB', 'PUB-3', '', 'user', 'alice', toDateTime64('2026-01-03 00:00:00', 3, 'UTC'), '{"marker":"public-history"}', 'history-public-topic', 'PUB', '', [], toDateTime64('2030-01-01 00:00:00', 3, 'UTC')),
		 (7004, 'issue.updated', 'PUB', 'PUB-4', '', 'user', 'alice', toDateTime64('2026-01-04 00:00:00', 3, 'UTC'), '{"marker":"history-before-no-issue"}', 'history-no-issue-topic', 'PUB', '', [], toDateTime64('2030-01-01 00:00:00', 3, 'UTC')),
		 (7005, 'issue.updated', 'PUB', 'PUB-5', '', 'user', 'alice', toDateTime64('2026-01-05 00:00:00', 3, 'UTC'), '{"marker":"history-old-time"}', 'history-old-time-topic', 'PUB', '', [], toDateTime64('2030-01-01 00:00:00', 3, 'UTC')),
		 (7006, 'issue.updated', 'PUB', 'PUB-6', '', 'user', 'alice', toDateTime64('2026-01-06 00:00:00', 3, 'UTC'), '{"marker":"history-old-issue"}', 'history-old-issue-topic', 'PUB', '', [], toDateTime64('2030-01-01 00:00:00', 3, 'UTC'))`,
		`INSERT INTO events.dispatch_events_history SELECT * FROM events.dispatch_events_history WHERE event_id = 7002`,
		`INSERT INTO events.dispatch_events VALUES
		 (7001, 'issue.updated', 'PUB', 'PUB-1', '', 'user', 'alice', toDateTime64('2026-01-01 00:00:00', 3, 'UTC'), '{"marker":"live"}', 'live-topic', 'PUB', '', [], toDateTime64('2026-01-01 00:00:00', 3, 'UTC')),
		 (7003, 'issue.updated', 'PRIV', 'PRIV-3', '', 'user', 'alice', toDateTime64('2026-02-03 00:00:00', 3, 'UTC'), '{"marker":"private-live"}', 'live-private-topic', 'PRIV', '', [], toDateTime64('2026-01-01 00:00:00', 3, 'UTC')),
		 (7004, 'issue.updated', 'PRIV', '', '', 'user', 'alice', toDateTime64('2026-02-04 00:00:00', 3, 'UTC'), '{"marker":"live-no-issue"}', 'live-no-issue-topic', 'PRIV', '', [], toDateTime64('2026-01-01 00:00:00', 3, 'UTC')),
		 (7005, 'issue.updated', 'PUB', 'PUB-5', '', 'user', 'alice', toDateTime64('2026-02-05 00:00:00', 3, 'UTC'), '{"marker":"live-new-time"}', 'live-new-time-topic', 'PUB', '', [], toDateTime64('2026-01-01 00:00:00', 3, 'UTC')),
		 (7006, 'issue.updated', 'PUB', 'PUB-66', '', 'user', 'alice', toDateTime64('2026-02-06 00:00:00', 3, 'UTC'), '{"marker":"live-new-issue"}', 'live-new-issue-topic', 'PUB', '', [], toDateTime64('2026-01-01 00:00:00', 3, 'UTC')),
		 (7007, 'issue.updated', 'PRIV', 'PRIV-7', '', 'user', 'alice', toDateTime64('2026-02-07 00:00:00', 3, 'UTC'), '{"marker":"private-tie"}', 'private-tie-topic', 'PRIV', '', [], toDateTime64('2026-01-01 00:00:00', 3, 'UTC')),
		 (7007, 'issue.updated', 'PUB', 'PUB-7', '', 'user', 'alice', toDateTime64('2026-02-07 00:00:00', 3, 'UTC'), '{"marker":"public-tie"}', 'public-tie-topic', 'PUB', '', [], toDateTime64('2030-01-01 00:00:00', 3, 'UTC'))`,
	} {
		if err := schema.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed live and history rows: %v", err)
		}
	}
	got := store.Query(t, telemetrytest.DispatchReader, `SELECT event_id, project, subject, JSONExtractString(payload, 'marker'), toYear(written_at)
		FROM events.dispatch_events_all WHERE event_id IN (7001, 7002, 7003) ORDER BY event_id`)
	want := "7001\tPUB\tlive-topic\tlive\t2026\n7002\tPUB\thistory-only-topic\thistory-only\t2030\n7003\tPRIV\tlive-private-topic\tprivate-live\t2026"
	if got != want {
		t.Fatalf("live-first union = %q, want %q", got, want)
	}
	public := store.Query(t, telemetrytest.Reader, `SELECT event_id FROM events.dispatch_events_public WHERE event_id IN (7001, 7002, 7003) ORDER BY event_id`)
	if public != "7001\n7002" {
		t.Fatalf("public live-first union = %q, want only 7001 and 7002", public)
	}
	genericTie := store.Query(t, telemetrytest.DispatchReader, `SELECT project, issue_key, subject FROM events.dispatch_events_all WHERE event_id = 7007`)
	issueTie := store.Query(t, telemetrytest.DispatchReader, `SELECT project, issue_key, subject FROM events.dispatch_events_for_issue(project = 'PRIV', issue_key = 'PRIV-7', since = '2026-01-01 00:00:00', until = '2026-03-01 00:00:00') WHERE event_id = 7007`)
	if genericTie != "PRIV\tPRIV-7\tprivate-tie-topic" || issueTie != genericTie {
		t.Errorf("two-live-key winner differs: generic=%q issue=%q", genericTie, issueTie)
	}
	if got := store.Query(t, telemetrytest.Reader, `SELECT count() FROM events.dispatch_events_public WHERE event_id = 7007`); got != "0" {
		t.Errorf("public generic view exposed a losing live row: %s", got)
	}
	if got := store.Query(t, telemetrytest.Reader, `SELECT count() FROM events.dispatch_events_for_issue_public(project = 'PUB', issue_key = 'PUB-7', since = '2026-01-01 00:00:00', until = '2026-03-01 00:00:00') WHERE event_id = 7007`); got != "0" {
		t.Errorf("public issue view exposed a losing live row: %s", got)
	}
	if got := store.Query(t, telemetrytest.DispatchReader, `SELECT count() FROM events.dispatch_events_all WHERE subject = 'history-topic'`); got != "0" {
		t.Errorf("subject filter exposed a losing history row: %s", got)
	}
	if got := store.Query(t, telemetrytest.DispatchReader, `SELECT count() FROM events.dispatch_events_all WHERE project = 'OTHER' AND issue_key = 'OTHER-1'`); got != "0" {
		t.Errorf("issue filter exposed a losing history row: %s", got)
	}
	if got := store.Query(t, telemetrytest.Reader, `SELECT count() FROM events.dispatch_events_public WHERE project_key = 'PUB' AND issue_key = 'PUB-3'`); got != "0" {
		t.Errorf("public issue filter exposed history behind a private live row: %s", got)
	}
	if got := store.Query(t, telemetrytest.DispatchReader, `SELECT count() FROM events.dispatch_events_all WHERE event_id = 7003 AND issued_at < toDateTime64('2026-02-01 00:00:00', 3, 'UTC')`); got != "0" {
		t.Errorf("time filter exposed a losing history row: %s", got)
	}
	if got := store.Query(t, telemetrytest.DispatchReader, `SELECT count() FROM events.dispatch_events_all WHERE event_id = 7003 AND issued_at >= toDateTime64('2026-02-01 00:00:00', 3, 'UTC')`); got != "1" {
		t.Errorf("live-time positive control = %s, want 1", got)
	}
	if got := store.Query(t, telemetrytest.Reader, `SELECT count() FROM events.dispatch_events_public WHERE event_id = 7003 AND issued_at < toDateTime64('2026-02-01 00:00:00', 3, 'UTC')`); got != "0" {
		t.Errorf("time filter exposed public history behind a private live row: %s", got)
	}
	issueReads := []struct {
		name, view, project, issue, since, until string
		login                                    telemetry.Login
		want                                     string
	}{
		{"changed project loses history", "dispatch_events_for_issue", "OTHER", "OTHER-1", "2026-01-01", "2026-03-01", telemetrytest.DispatchReader, "0"},
		{"live winner", "dispatch_events_for_issue", "PUB", "PUB-1", "2026-01-01", "2026-03-01", telemetrytest.DispatchReader, "1"},
		{"history only", "dispatch_events_for_issue", "PUB", "PUB-2", "2026-01-01", "2026-03-01", telemetrytest.DispatchReader, "1"},
		{"no-issue live suppresses history", "dispatch_events_for_issue", "PUB", "PUB-4", "2026-01-01", "2026-03-01", telemetrytest.DispatchReader, "0"},
		{"no-issue live positive", "dispatch_events_for_issue", "PRIV", "", "2026-01-01", "2026-03-01", telemetrytest.DispatchReader, "1"},
		{"old time loses history", "dispatch_events_for_issue", "PUB", "PUB-5", "2026-01-01", "2026-02-01", telemetrytest.DispatchReader, "0"},
		{"new time live positive", "dispatch_events_for_issue", "PUB", "PUB-5", "2026-02-01", "2026-03-01", telemetrytest.DispatchReader, "1"},
		{"changed issue loses history", "dispatch_events_for_issue", "PUB", "PUB-6", "2026-01-01", "2026-03-01", telemetrytest.DispatchReader, "0"},
		{"changed issue live positive", "dispatch_events_for_issue", "PUB", "PUB-66", "2026-01-01", "2026-03-01", telemetrytest.DispatchReader, "1"},
		{"private winner", "dispatch_events_for_issue_public", "PUB", "PUB-3", "2026-01-01", "2026-03-01", telemetrytest.Reader, "0"},
		{"public live", "dispatch_events_for_issue_public", "PUB", "PUB-1", "2026-01-01", "2026-03-01", telemetrytest.Reader, "1"},
		{"public history", "dispatch_events_for_issue_public", "PUB", "PUB-2", "2026-01-01", "2026-03-01", telemetrytest.Reader, "1"},
		{"private no-issue live", "dispatch_events_for_issue_public", "PRIV", "", "2026-01-01", "2026-03-01", telemetrytest.Reader, "0"},
	}
	for _, read := range issueReads {
		query := fmt.Sprintf("SELECT count() FROM events.%s(project = '%s', issue_key = '%s', since = '%s 00:00:00', until = '%s 00:00:00')", read.view, read.project, read.issue, read.since, read.until)
		if got := store.Query(t, read.login, query); got != read.want {
			t.Errorf("%s = %s, want %s", read.name, got, read.want)
		}
	}
	deniedIssueView := "SELECT count() FROM events.dispatch_events_for_issue(project = 'PUB', issue_key = 'PUB-1', since = '2026-01-01 00:00:00', until = '2026-03-01 00:00:00')"
	if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), deniedIssueView); !telemetry.IsCode(err, accessDenied) {
		t.Errorf("legion_reader reading unrestricted parameterized issue view = %v, want ACCESS_DENIED", err)
	}
	if got := store.Query(t, telemetrytest.DispatchReader, `SELECT count() FROM events.dispatch_events_for_issue(project = 'PUB', issue_key = 'PUB-1', since = '2026-01-01 00:00:00', until = '2026-03-01 00:00:00') WHERE subject = 'history-topic'`); got != "0" {
		t.Errorf("subject filter exposed a losing history row in the issue view: %s", got)
	}
	if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events.dispatch_events_all"); !telemetry.IsCode(err, accessDenied) {
		t.Errorf("legion_reader reading unrestricted live-first union = %v, want ACCESS_DENIED", err)
	}
	if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events.dispatch_events_history"); !telemetry.IsCode(err, accessDenied) {
		t.Errorf("legion_reader reading raw history = %v, want ACCESS_DENIED", err)
	}
	if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events.dispatch_events"); !telemetry.IsCode(err, accessDenied) {
		t.Errorf("legion_reader reading raw live events = %v, want ACCESS_DENIED", err)
	}
}

// History remains visible in the public event view without being counted as new bus traffic.
func TestDispatchHistoryDoesNotAdvanceLiveFreshness(t *testing.T) {
	store := migratedStore(t)
	schema := store.Client(telemetrytest.Schema)
	for _, statement := range []string{
		`INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, written_at)
		 VALUES ('PUB', 'public', 1, 1, toDateTime64('2026-01-01 00:00:00', 3, 'UTC'))`,
		`INSERT INTO events.dispatch_events_history VALUES
		 (7100, 'issue.updated', 'PUB', 'PUB-1', '', 'user', 'alice', toDateTime64('2026-01-01 00:00:00', 3, 'UTC'), '{}', 'history-topic', 'PUB', '', [], toDateTime64('2030-01-01 00:00:00', 3, 'UTC'))`,
	} {
		if err := schema.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	if got := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.dispatch_events_public WHERE event_id = 7100"); got != "1" {
		t.Fatalf("history-only public event count = %s, want 1", got)
	}
	if got := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.bus_freshness WHERE lane = 'dispatch'"); got != "0" {
		t.Fatalf("history advanced live freshness: %s rows", got)
	}
	if err := schema.Exec(t.Context(), `INSERT INTO events.dispatch_events VALUES
		(7101, 'issue.updated', 'PUB', 'PUB-1', '', 'user', 'alice', toDateTime64('2026-01-01 00:00:00', 3, 'UTC'), '{}', 'live-topic', 'PUB', '', [], toDateTime64('2026-01-01 00:00:00', 3, 'UTC'))`); err != nil {
		t.Fatal(err)
	}
	if got := store.Query(t, telemetrytest.Reader, "SELECT sum(row_count) FROM events.bus_freshness WHERE lane = 'dispatch'"); got != "1" {
		t.Fatalf("live freshness control = %s, want 1", got)
	}
}

// Compare the issue read with the live table and an intentionally unfiltered control, using the
// real Dispatch reader role and its server-side limits. Query-log rows are the measurement.
func TestDispatchHistoryIssueReadUnderReaderLimits(t *testing.T) {
	store := migratedStore(t)
	ctx := t.Context()
	schema := store.Client(telemetrytest.Schema)
	for _, table := range []string{"dispatch_events", "dispatch_events_history"} {
		base, rows := 1000000, 200000
		if table == "dispatch_events_history" {
			base, rows = 2000000, 4000000
		}
		statement := fmt.Sprintf(`INSERT INTO events.%s
			SELECT toUInt64(number + %d), 'issue.updated', concat('P', toString(number %% 100)),
			       concat('P', toString(number %% 100), '-', toString(intDiv(number, 100) %% 1000)),
			       '', 'user', 'alice', toDateTime64('2026-01-01 00:00:00', 3, 'UTC'), concat('{"body":"', repeat('x', 256), '"}'),
			       'fixture', concat('P', toString(number %% 100)), '', emptyArrayString(), toDateTime64('2026-01-01 00:00:00', 3, 'UTC')
			FROM numbers(%d)`, table, base, rows)
		if err := schema.Exec(ctx, statement); err != nil {
			t.Fatalf("seed %s: %v", table, err)
		}
	}
	t.Log("synthetic fixture: 200000 live and 4000000 history rows, 100 projects, 1000 issues per project, 256-byte bodies, issues round-robin by ID; production payload distribution, locality, concurrency and hardware are not modeled")
	const projection = `event_id, project, issue_key, type, actor_kind, actor_id, issued_at, payload, subject, owner, parties, written_at`
	const filter = `project = 'P1' AND issue_key = 'P1-1' AND issued_at >= toDateTime64('2026-01-01 00:00:00', 3, 'UTC') AND issued_at < toDateTime64('2026-02-01 00:00:00', 3, 'UTC')`
	reads := []struct {
		label, statement string
		want             int
	}{
		{"unfiltered-control", `SELECT event_id FROM (SELECT event_id, project, issue_key, issued_at, row_number() OVER (ORDER BY event_id) AS scan_guard FROM events.dispatch_events_all) WHERE ` + filter + ` AND scan_guard > 0 ORDER BY event_id`, 42},
		{"plain", `SELECT ` + projection + ` FROM events.dispatch_events FINAL WHERE ` + filter + ` ORDER BY event_id`, 2},
		{"global-negative", `SELECT ` + projection + ` FROM events.dispatch_events_all WHERE ` + filter + ` ORDER BY event_id`, 0},
		{"issue", `SELECT ` + projection + ` FROM events.dispatch_events_for_issue(project = 'P1', issue_key = 'P1-1', since = '2026-01-01 00:00:00', until = '2026-02-01 00:00:00') ORDER BY event_id`, 42},
	}
	var controlCode int
	for _, read := range reads {
		statement := read.statement + ` SETTINGS log_comment = 'dispatch-history-perf-` + read.label + `'`
		got, err := store.Client(telemetrytest.DispatchReader).Query(ctx, statement)
		if err != nil && read.label == "unfiltered-control" {
			// Error codes from ClickHouse 26.8.34.13's src/Common/ErrorCodes.cpp:
			// TIMEOUT_EXCEEDED, MEMORY_LIMIT_EXCEEDED, and TOO_MANY_BYTES.
			for _, code := range []int{159, 241, 307} {
				if telemetry.IsCode(err, code) {
					controlCode = code
				}
			}
			if controlCode == 0 {
				t.Fatalf("unfiltered control failed for a reason other than a reader limit: %v", err)
			}
		} else if read.label == "global-negative" {
			if !telemetry.IsCode(err, tooManyBytes) {
				t.Fatalf("global issue read = %v, want TOO_MANY_BYTES (%d) as the measured control", err, tooManyBytes)
			}
		} else if err != nil {
			t.Errorf("%s reader query failed under its real limits: %v", read.label, err)
		} else {
			rows := strings.Split(strings.TrimSpace(got), "\n")
			if strings.TrimSpace(got) == "" {
				rows = nil
			}
			if len(rows) != read.want {
				t.Errorf("%s returned %d rows, want %d", read.label, len(rows), read.want)
			}
			for _, row := range rows {
				fields := strings.Split(row, "\t")
				if read.label == "unfiltered-control" {
					if len(fields) != 1 {
						t.Fatalf("unfiltered control returned an incomplete event ID")
					}
				} else if len(fields) != 12 || len(fields[7]) != 267 {
					t.Fatalf("%s returned an incomplete timeline projection", read.label)
				}
			}
		}
	}
	if err := store.Client(telemetrytest.Admin).Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	measurements := map[string]uint64{}
	for _, read := range reads {
		log := store.Query(t, telemetrytest.Admin, `SELECT read_rows, read_bytes, query_duration_ms, exception_code FROM system.query_log
			WHERE log_comment = 'dispatch-history-perf-`+read.label+`' AND type != 'QueryStart' ORDER BY event_time_microseconds DESC LIMIT 1`)
		fields := strings.Split(log, "\t")
		if len(fields) != 4 {
			t.Fatalf("UNKNOWN: no query-log result for %s: %q", read.label, log)
		}
		rows, errRows := strconv.ParseUint(fields[0], 10, 64)
		bytesRead, errBytes := strconv.ParseUint(fields[1], 10, 64)
		millis, errMillis := strconv.ParseUint(fields[2], 10, 64)
		if errRows != nil || errBytes != nil || errMillis != nil {
			t.Fatalf("%s query-log measurement is invalid: %q", read.label, log)
		}
		if read.label == "unfiltered-control" {
			if controlCode != 0 && fields[3] != strconv.Itoa(controlCode) {
				t.Fatalf("unfiltered control error %d disagrees with query log %s", controlCode, fields[3])
			}
			if controlCode == 0 && fields[3] == "0" && rows < 4_000_000 {
				t.Fatalf("unfiltered control read only %d rows, want the full history fixture", rows)
			}
			if controlCode == 0 && fields[3] != "0" {
				t.Fatalf("unfiltered control reported success but query log has exception %s", fields[3])
			}
		}
		if read.label == "global-negative" && fields[3] != strconv.Itoa(tooManyBytes) {
			t.Errorf("global issue negative control query log = %q, want exception %d", log, tooManyBytes)
		}
		if read.label != "unfiltered-control" && read.label != "global-negative" && (fields[3] != "0" || bytesRead >= 200_000_000 || millis >= 5000) {
			t.Errorf("%s read %d bytes in %d ms, outside the real Dispatch reader limits", read.label, bytesRead, millis)
		}
		measurements[read.label] = rows
		t.Logf("%s (legion_dispatch_reader): %d rows, %d bytes, %d ms, exception %s", read.label, rows, bytesRead, millis, fields[3])
	}
	if measurements["unfiltered-control"] == 0 || measurements["plain"] >= measurements["unfiltered-control"] {
		t.Fatalf("UNKNOWN: the non-pushdown control did not read more rows than the selective live query: %+v", measurements)
	}
	if measurements["issue"] >= measurements["unfiltered-control"] {
		t.Errorf("parameterized issue read did not reduce rows against the non-pushdown control: %+v", measurements)
	}
}

// Reapply the migration's actual projection statements over an existing part; old history must
// not be silently left without the issue projection.
func TestDispatchHistoryIssueProjectionMaterializesExistingParts(t *testing.T) {
	store := migratedStore(t)
	ctx := t.Context()
	schema := store.Client(telemetrytest.Schema)
	if err := schema.Exec(ctx, "ALTER TABLE events.dispatch_events_history DROP PROJECTION by_issue"); err != nil {
		t.Fatal(err)
	}
	if err := schema.Exec(ctx, `INSERT INTO events.dispatch_events_history VALUES
		(8100, 'issue.updated', 'PRJ', 'PRJ-1', '', 'user', 'alice', toDateTime64('2026-01-01 00:00:00', 3, 'UTC'), '{}', 'history-topic', 'PRJ', '', [], toDateTime64('2026-01-01 00:00:00', 3, 'UTC'))`); err != nil {
		t.Fatal(err)
	}
	files, err := telemetry.SchemaFiles.ReadDir("schema")
	if err != nil {
		t.Fatal(err)
	}
	var migration string
	for _, file := range files {
		if strings.HasSuffix(file.Name(), "_dispatch_event_history.up.sql") {
			if migration != "" {
				t.Fatal("more than one Dispatch history view migration")
			}
			migration = "schema/" + file.Name()
		}
	}
	if migration == "" {
		t.Fatal("Dispatch history view migration is absent")
	}
	text, err := telemetry.SchemaFiles.ReadFile(migration)
	if err != nil {
		t.Fatal(err)
	}
	statements, err := telemetry.Statements(string(text))
	if err != nil {
		t.Fatal(err)
	}
	var add, materialize string
	for _, statement := range statements {
		if strings.Contains(statement, "ADD PROJECTION IF NOT EXISTS by_issue") {
			add = statement
		}
		if strings.Contains(statement, "MATERIALIZE PROJECTION by_issue") {
			materialize = statement
		}
	}
	if add == "" || materialize == "" {
		t.Fatal("migration does not contain both projection statements")
	}
	if err := schema.Exec(ctx, add); err != nil {
		t.Fatal(err)
	}
	const count = `SELECT coalesce(sum(rows), 0) FROM system.projection_parts WHERE database = 'events' AND table = 'dispatch_events_history' AND name = 'by_issue' AND active`
	if got := store.Query(t, telemetrytest.Admin, count); got != "0" {
		t.Fatalf("control: an unmaterialized old part has %s projection rows, want 0", got)
	}
	if err := schema.Exec(ctx, materialize); err != nil {
		t.Fatal(err)
	}
	if got := store.Query(t, telemetrytest.Admin, count); got != "1" {
		t.Fatalf("materialized old part has %s projection rows, want 1", got)
	}
	query := `SELECT event_id FROM events.dispatch_events_for_issue(project = 'PRJ', issue_key = 'PRJ-1', since = '2026-01-01 00:00:00', until = '2026-02-01 00:00:00')`
	if got := store.Query(t, telemetrytest.DispatchReader, query); got != "8100" {
		t.Fatalf("old history after materialization = %q, want 8100", got)
	}
}
