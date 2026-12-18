package telemetry_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

// ciReadDeadline bounds the wait for events.nats_ci to read a stream that appeared after it was
// made. ClickHouse's NATS tables try their subscriptions again every few seconds (nats_reconnect_wait,
// 5 s by default), so three minutes is a table that does not try again.
const ciReadDeadline = 3 * time.Minute

// Until a deployment switches its CI lane on, its NATS has no ENVOY_CI_EVENTS stream and no
// clickhouse-ci durable, and Dispatch applies the migrations at boot all the same. On such a NATS
// every migration applies, the notification lane's rows are stored, events.nats_ci exists, and the
// server answers; once the stream and the durable appear, events.nats_ci reads the CI lane with no
// restart of the table or the server. Control: the CI case's rows are none before the stream
// exists, so the last check reads rows the new stream brought.
func TestTheMigrationsApplyBeforeTheCIStreamExists(t *testing.T) {
	options := telemetrytest.EnvOptions()
	options.WithoutCI = true
	store := telemetrytest.Start(t, options)
	if applied := store.Migrate(t); len(applied) == 0 {
		t.Fatal("the run applied no version on a store with no CI stream")
	}
	store.GrantReaders(t)
	if made := store.Query(t, telemetrytest.Admin, "SELECT count() FROM system.tables WHERE database = 'events' AND name = 'nats_ci'"); made != "1" {
		t.Fatalf("events.nats_ci exists %s times after the migrations, want once", made)
	}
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
	store.ProvisionCI(t)
	appeared := time.Now()
	jobs.PublishOnce(t, store, telemetrytest.Direct)
	for count(t, store, ciRows) == 0 {
		if time.Since(appeared) > ciReadDeadline {
			t.Fatalf("events.nats_ci read no message within %s of its stream and durable appearing: it needs a restart to read them", ciReadDeadline)
		}
		time.Sleep(time.Second)
	}
	t.Logf("events.nats_ci read the CI stream %s after it appeared, with no restart", time.Since(appeared).Round(time.Second))
	store.Settle(t)
	jobs.Check(t, store)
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

// legion_reader reads every table of the migrations but the NATS tables, a read of which would
// take messages from the durable; legion_dispatch_reader reads the same under Dispatch's read
// limits, which a query can lower, cannot raise, and cannot take away by setting one to 0, which
// ClickHouse reads as no limit; a read past a limit fails. Each limit's control is the same query
// as legion_reader, which runs under no such limit and answers it.
func TestTheReaderRolesReadTheStoreUnderTheirLimits(t *testing.T) {
	store := migratedStore(t)
	tables := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT name FROM system.tables WHERE database = 'events' AND engine NOT IN ('MaterializedView', 'NATS') ORDER BY name"))
	if len(tables) < len(telemetrytest.TypedTables)+2 {
		t.Fatalf("the migrations made %d tables, %v; want the typed tables, events.bus and the version table", len(tables), tables)
	}
	for _, login := range []telemetry.Login{telemetrytest.Reader, telemetrytest.DispatchReader} {
		for _, table := range tables {
			store.Query(t, login, "SELECT count() FROM events."+table)
		}
		for _, table := range []string{"nats_notifications", "nats_ci"} {
			if _, err := store.Client(login).Query(t.Context(), "SELECT count() FROM events."+table); !telemetry.IsCode(err, accessDenied) {
				t.Errorf("%s reading events.%s = %v, want ACCESS_DENIED", login.User, table, err)
			}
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
