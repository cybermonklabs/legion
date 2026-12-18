package telemetry_test

import (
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
	absent := 0
	for waited := time.Now(); absent < 2; absent = ciConnectFailures(store.ReaderLog(t)) {
		if time.Since(waited) > 30*time.Second {
			t.Fatalf("the reader logged %d failed connects of its CI input in 30 s while the CI stream was absent, want two or more\nits log:\n%s", absent, store.ReaderLog(t))
		}
		time.Sleep(100 * time.Millisecond)
	}
	store.ProvisionCI(t)
	appeared := time.Now()
	jobs.PublishOnce(t, store, telemetrytest.Direct)
	for count(t, store, ciRows) == 0 {
		if time.Since(appeared) > ciReadDeadline {
			t.Fatalf("the reader read no message within %s of the CI stream and durable appearing: it needs a restart to read them\nits log:\n%s", ciReadDeadline, store.ReaderLog(t))
		}
		time.Sleep(100 * time.Millisecond)
	}
	read := time.Since(appeared)
	after := ciConnectFailures(store.ReaderLog(t))
	store.Settle(t)
	jobs.Check(t, store)
	time.Sleep(5 * time.Second)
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
// project's, and the tables Dispatch's rows reach it from only through the views that leave a
// private project's rows out (dispatch_events_public, dispatch_records_public, bus_freshness).
var readerWithheld = []string{"bus", "bus_in", "dispatch_events", "dispatch_records", "project_visibility"}

// The reader roles' grants and limits. legion_dispatch_reader reads every table and view of the
// migrations; legion_reader reads each but readerWithheld, the three views among them, and is
// refused each of readerWithheld (ACCESS_DENIED), each refusal's control being
// legion_dispatch_reader's answer to the same query. legion_dispatch_reader reads under
// Dispatch's read limits, which a query can lower, cannot raise, and cannot take away by setting
// one to 0, which ClickHouse reads as no limit; a read past a limit fails. Each limit's control is
// the same query as legion_reader, which runs under no such limit and answers it.
func TestTheReaderRolesReadTheStoreUnderTheirLimits(t *testing.T) {
	store := migratedStore(t)
	tables := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT name FROM system.tables WHERE database = 'events' AND engine != 'MaterializedView' ORDER BY name"))
	made := slices.Concat([]string{"dispatch_events_public", "dispatch_records_public", "bus_freshness", "legion_schema_versions"},
		readerWithheld, slices.Collect(maps.Keys(telemetrytest.TypedTables)))
	for _, want := range made {
		if !slices.Contains(tables, want) {
			t.Fatalf("the migrations made %v, which lacks events.%s", tables, want)
		}
	}
	for _, table := range tables {
		store.Query(t, telemetrytest.DispatchReader, "SELECT count() FROM events."+table)
		if !slices.Contains(readerWithheld, table) {
			store.Query(t, telemetrytest.Reader, "SELECT count() FROM events."+table)
			continue
		}
		if _, err := store.Client(telemetrytest.Reader).Query(t.Context(), "SELECT count() FROM events."+table); !telemetry.IsCode(err, accessDenied) {
			t.Errorf("legion_reader reading events.%s = %v, want ACCESS_DENIED", table, err)
		}
	}
	settings := "SELECT getSetting('max_execution_time'), getSetting('max_threads'), getSetting('max_memory_usage'), getSetting('max_bytes_to_read'), getSetting('max_result_rows'), getSetting('read_overflow_mode'), getSetting('result_overflow_mode'), getSetting('timeout_overflow_mode')"
	if got, want := store.Query(t, telemetrytest.DispatchReader, settings), "5\t2\t2000000000\t200000000\t100000\tthrow\tthrow\tthrow"; got != want {
		t.Errorf("legion_dispatch_reader's limits are %q, want %q", got, want)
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
// lacks. TestTheReferencePageCheckFindsAColumnThePageLacks is its control.
func TestTheReferencePageListsEveryColumn(t *testing.T) {
	store := migratedStore(t)
	columns := store.Query(t, telemetrytest.Admin, "SELECT table, name, type FROM system.columns WHERE database = 'events' AND table IN (SELECT name FROM system.tables WHERE database = 'events' AND engine != 'MaterializedView') ORDER BY table, position")
	page, err := os.ReadFile("REFERENCE.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range referenceProblems(columnsOf(columns), string(page)) {
		t.Error(problem)
	}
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
// empty; a project of "" is an issue event of no project, on its legacy subject alone.
func dispatchEvent(t *testing.T, id int64, project, issue, kind string, payload any) telemetrytest.Publish {
	t.Helper()
	event := model.Event{ID: id, Project: project, Type: kind, Actor: model.Actor{Kind: "session", ID: "ses_private_rule"},
		CreatedAt: time.Now().UTC(), Payload: payload}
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
// envelope (outbox.Envelope) on notifications.dispatch.record.<PROJECT>.<KEY>.step.recorded alone.
func dispatchRecord(t *testing.T, id int64, project, issue string) telemetrytest.Publish {
	t.Helper()
	item, err := outbox.Envelope(model.Event{ID: id, IssueKey: &issue, Project: project, Type: "step.recorded",
		Actor: model.Actor{Kind: "session", ID: "legion-daemon:" + project}, CreatedAt: time.Now().UTC(),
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
	copies := 0
	for waited := time.Now(); copies < 2 && time.Since(waited) < 3*time.Minute; time.Sleep(200 * time.Millisecond) {
		copies = count(t, store, "SELECT count() FROM events.bus WHERE subject = '"+subject+"' AND written_at >= toDateTime64('"+held+"', 3, 'UTC')")
	}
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
