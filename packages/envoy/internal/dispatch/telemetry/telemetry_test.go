package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The embedded set passes every check pgmigrate.Load makes, the libpg_query parse LoadBuilt
// leaves out included, so the set the runner reads at boot is one the loader takes whole. The
// runner sends each file's text as it is, so no file holds a {{...}} token for a deployment to
// fill.
func TestTheEmbeddedSchemaPassesEveryCheckLoadMakes(t *testing.T) {
	t.Parallel()
	migrations, err := pgmigrate.Load(schemaFiles, schemaDir)
	if err != nil {
		t.Fatalf("pgmigrate.Load refuses the embedded schema: %v", err)
	}
	if len(migrations) == 0 {
		t.Fatal("pgmigrate.Load read no migration in the embedded schema; the test read nothing")
	}
	for _, migration := range migrations {
		if strings.Contains(migration.SQL, "{{") {
			t.Errorf("%s holds a {{...}} token, which nothing fills", migration.Name)
		}
		statements, err := Statements(migration.SQL)
		if err != nil || len(statements) == 0 {
			t.Errorf("%s splits into %d statements, %v; want one or more", migration.Name, len(statements), err)
		}
	}
}

// Statements splits at each semicolon outside a string, a quoted name and a comment, drops what
// holds only comments, and refuses a string or a block comment left open.
func TestStatementsSplitsAtTheSemicolonsBetweenStatements(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, text string
		want       []string
		refused    bool
	}{
		{name: "two statements", text: "SELECT 1;\nSELECT 2;\n", want: []string{"SELECT 1", "SELECT 2"}},
		{name: "a last statement with no semicolon", text: "SELECT 1;\nSELECT 2", want: []string{"SELECT 1", "SELECT 2"}},
		{name: "a semicolon in a string", text: "SELECT 'a;b';", want: []string{"SELECT 'a;b'"}},
		{name: "a doubled quote in a string", text: "SELECT 'it''s;';SELECT 2", want: []string{"SELECT 'it''s;'", "SELECT 2"}},
		{name: "a backslash-escaped quote in a string", text: `SELECT 'a\';b';SELECT 2`, want: []string{`SELECT 'a\';b'`, "SELECT 2"}},
		{name: "a semicolon in a quoted name", text: "SELECT 1 AS `a;b`; SELECT 1 AS \"c;d\"", want: []string{"SELECT 1 AS `a;b`", `SELECT 1 AS "c;d"`}},
		{name: "a semicolon and a quote in a line comment", text: "-- it's; here\nSELECT 1;", want: []string{"-- it's; here\nSELECT 1"}},
		{name: "a semicolon in a block comment", text: "/* a; b */ SELECT 1;", want: []string{"/* a; b */ SELECT 1"}},
		{name: "a file of comments only", text: "-- nothing\n/* here */\n;\n", want: nil},
		{name: "a string left open", text: "SELECT 'a;", refused: true},
		{name: "a block comment left open", text: "SELECT 1; /* a", refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := Statements(row.text)
			if row.refused {
				if err == nil {
					t.Fatalf("Statements(%q) = %q, want a refusal", row.text, got)
				}
				return
			}
			if err != nil || !slices.Equal(got, row.want) {
				t.Fatalf("Statements(%q) = %q, %v; want %q", row.text, got, err, row.want)
			}
		})
	}
}

// fakeClickHouse answers the runner's statements as a ClickHouse whose version table holds
// recorded and whose projects read as projects (heldVisibilitiesStatement), and records each
// statement and whether the runner's lock was held when it came.
type fakeClickHouse struct {
	mu         sync.Mutex
	recorded   string
	projects   string
	statements []string
	unlocked   []string
	held       bool
	failAt     string
	failures   int
}

func (f *fakeClickHouse) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	statement := string(body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statements = append(f.statements, statement)
	if !f.held {
		f.unlocked = append(f.unlocked, statement)
	}
	switch {
	case f.failAt != "" && f.failures > 0 && strings.Contains(statement, f.failAt):
		f.failures--
		w.Header().Set("X-ClickHouse-Exception-Code", "999")
		http.Error(w, "Code: 999. DB::Exception: refused by the test", http.StatusInternalServerError)
	case strings.HasPrefix(statement, "SELECT version"):
		_, _ = io.WriteString(w, f.recorded)
	case statement == heldVisibilitiesStatement:
		_, _ = io.WriteString(w, f.projects)
	}
}

// lock is a Lock that marks the fake's lock held around fn.
func (f *fakeClickHouse) lock(ctx context.Context, fn func(context.Context, func(context.Context) error) error) error {
	f.mu.Lock()
	f.held = true
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.held = false
		f.mu.Unlock()
	}()
	return Unlocked(ctx, fn)
}

func startFake(t *testing.T, fake *fakeClickHouse) *Client {
	t.Helper()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	client := NewClient(server.URL, Login{User: "legion_schema", Password: "secret"})
	// A parallel test's server closes the default transport's idle connections on cleanup.
	// Use this server's own transport so that cleanup cannot interrupt a migration POST here.
	client.http.Transport = server.Client().Transport
	return client
}

// Every statement of a run, the version table's own and the read of the recorded versions
// included, goes while the lock is held, and each migration's statements go in order before its
// version is recorded, migration by migration in version order. Control: a runner that read the
// versions before it took the lock would send that read unlocked, which the first check fails on.
func TestMigrateSendsEveryStatementWhileTheLockIsHeld(t *testing.T) {
	t.Parallel()
	fake := &fakeClickHouse{}
	applied, err := Migrate(context.Background(), startFake(t, fake), fake.lock)
	if err != nil {
		t.Fatalf("Migrate = %v", err)
	}
	migrations, _ := embeddedSchema()
	if len(applied) != len(migrations) {
		t.Fatalf("applied %v, want every embedded version", applied)
	}
	if len(fake.unlocked) > 0 {
		t.Errorf("statements sent without the lock: %q", fake.unlocked)
	}
	if len(fake.statements) < 2 || fake.statements[0] != versionTableDDL || fake.statements[1] != readRecordedStatement {
		t.Fatalf("the run did not open with the version table's DDL and the read of the recorded versions: %q", fake.statements[:min(2, len(fake.statements))])
	}
	at := 2
	for _, migration := range migrations {
		statements, err := Statements(migration.SQL)
		if err != nil {
			t.Fatal(err)
		}
		if at+len(statements)+1 > len(fake.statements) {
			t.Fatalf("the run sent %d statements, too few for %s's %d and its record", len(fake.statements), migration.Name, len(statements))
		}
		if !slices.Equal(fake.statements[at:at+len(statements)], statements) {
			t.Errorf("%s's statements were not sent in their order", migration.Name)
		}
		if record := fake.statements[at+len(statements)]; !strings.HasPrefix(record, "INSERT INTO events.legion_schema_versions") || !strings.Contains(record, migration.Checksum) {
			t.Errorf("after %s's statements the run sent %q, want the record of the migration with its checksum", migration.Name, record)
		}
		at += len(statements) + 1
	}
	if at != len(fake.statements) {
		t.Errorf("the run sent %d statements, want %d: the version table, the read, and each migration's statements and record", len(fake.statements), at)
	}
}

// recordedRows is the version table's answer for migrations, each recorded as the runner records
// it, with checksum's text for the checksum it applied.
func recordedRows(migrations []pgmigrate.Migration, checksum func(pgmigrate.Migration) string) string {
	var rows strings.Builder
	for _, migration := range migrations {
		identity := migration.RecordedIdentity()
		fmt.Fprintf(&rows, `{"version":%d,"name":%q,"checksum":%q,"applied_checksum":%q}`+"\n", migration.Version, identity.Name, identity.Checksum, checksum(migration))
	}
	return rows.String()
}

// A store that records every embedded version under its own file applies nothing; one that
// records a version's applied text as other text refuses the run before it applies anything, with
// a message that names the version and offers no drop of the store.
func TestMigrateAppliesNothingRecordedAndRefusesAnotherFilesVersion(t *testing.T) {
	t.Parallel()
	migrations, _ := embeddedSchema()
	current := &fakeClickHouse{recorded: recordedRows(migrations, func(m pgmigrate.Migration) string { return m.Checksum })}
	applied, err := Migrate(context.Background(), startFake(t, current), current.lock)
	if err != nil || len(applied) != 0 {
		t.Fatalf("Migrate over a current store = %v, %v; want nothing applied", applied, err)
	}
	if len(current.statements) != 2 {
		t.Errorf("a current store was sent %d statements, want the version table and the read alone", len(current.statements))
	}
	first := migrations[0].Version
	other := &fakeClickHouse{recorded: recordedRows(migrations, func(m pgmigrate.Migration) string {
		if m.Version == first {
			return strings.Repeat("0", 64)
		}
		return m.Checksum
	})}
	applied, err = Migrate(context.Background(), startFake(t, other), other.lock)
	if !pgmigrate.IsRefusal(err) || len(applied) != 0 {
		t.Fatalf("Migrate over another text of version %d = %v, %v; want a refusal and nothing applied", first, applied, err)
	}
	if len(other.statements) != 2 {
		t.Errorf("a refused run was sent %d statements, want the version table and the read alone", len(other.statements))
	}
	if message := err.Error(); !strings.Contains(message, "version "+strconv.Itoa(first)) || strings.Contains(message, "drop") || strings.Contains(message, "reset") {
		t.Errorf("the refusal says %q; want version %d named and no drop or reset of the store offered", message, first)
	}
}

// MigrateBase's store holds every version of the base where the change adds a file, one older than
// the base's newest included, so that file runs after the newer ones as a running store applies it;
// where the change adds none, or no base is named, the store lacks the base's two newest, so that one
// pass of the runner applies several. Control: a MigrateBase that left the base's newest out beside a
// change's older file would apply the newest too, which the row of the older file fails on.
func TestMigrateBaseHoldsTheBasesVersions(t *testing.T) {
	t.Parallel()
	migrations, err := embeddedSchema()
	if err != nil || len(migrations) < 3 {
		t.Fatalf("embeddedSchema = %d migrations, %v; want three or more", len(migrations), err)
	}
	names := make([]string, len(migrations))
	versions := make([]int, len(migrations))
	for index, migration := range migrations {
		names[index] = migration.Name
		versions[index] = migration.Version
	}
	newest := len(migrations) - 1
	for _, row := range []struct {
		name string
		base []string
		want []int
	}{
		{"no base named", nil, versions[:newest-1]},
		{"the change adds none", names, versions[:newest-1]},
		{"the change adds the newest", names[:newest], versions[:newest]},
		{"the change adds a file older than the base's newest", slices.Delete(slices.Clone(names), newest-1, newest), slices.Delete(slices.Clone(versions), newest-1, newest)},
		{"the change adds two", names[:newest-1], versions[:newest-1]},
	} {
		fake := &fakeClickHouse{}
		applied, err := MigrateBase(context.Background(), startFake(t, fake), row.base)
		if err != nil {
			t.Fatalf("%s: MigrateBase = %v", row.name, err)
		}
		if !slices.Equal(applied, row.want) {
			t.Errorf("%s: MigrateBase applied %d versions, want %d: lacked %v, want %v", row.name, len(applied), len(row.want), slices.DeleteFunc(slices.Clone(versions), func(version int) bool { return slices.Contains(applied, version) }), slices.DeleteFunc(slices.Clone(versions), func(version int) bool { return slices.Contains(row.want, version) }))
		}
	}
}

// Run tries again after each failed run, pausing retry between them, and returns once a run
// applies every migration. Control: a Run that gave up after its first failure would return with
// the store unmigrated, which the record check fails on.
func TestRunTriesAgainUntilARunAppliesEveryMigration(t *testing.T) {
	t.Parallel()
	fake := &fakeClickHouse{failAt: "CREATE TABLE IF NOT EXISTS events.bus", failures: 2}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	clk := clocktest.New(time.Unix(0, 0))
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(t.Context(), Config{URL: server.URL, Schema: Login{User: "legion_schema"}}, fake.lock, noProjects, clk, time.Hour)
	}()
	for range 2 {
		due := clk.Now().Add(time.Hour)
		clk.AwaitArmedAt(t, "the migration retry", due)
		clk.Set(due)
	}
	testwait.Receive(t, "Run to return once a run applies every migration", done)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.failures != 0 {
		t.Errorf("Run returned with %d refusals still to come", fake.failures)
	}
	if last := fake.statements[len(fake.statements)-1]; !strings.HasPrefix(last, "INSERT INTO events.legion_schema_versions") {
		t.Errorf("Run's last statement is %q, want the record of the migration", last)
	}
}

// Run returns once its context ends, while it pauses between two failed runs.
func TestRunReturnsWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	const failures = 1 << 30
	fake := &fakeClickHouse{failAt: "CREATE TABLE IF NOT EXISTS events.bus", failures: failures}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	clk := clocktest.New(time.Unix(0, 0))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx, Config{URL: server.URL, Schema: Login{User: "legion_schema"}}, fake.lock, noProjects, clk, time.Hour)
	}()
	clk.AwaitArmedAt(t, "the migration retry before cancellation", clk.Now().Add(time.Hour))
	cancel()
	testwait.Receive(t, "Run to return once its context ended", done)
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if attempts := failures - fake.failures; attempts != 1 {
		t.Fatalf("a canceled run attempted the failing migration %d times; want once", attempts)
	}
}

// noProjects is a boot snapshot of a Dispatch that holds no project.
func noProjects(context.Context) ([]Visibility, error) { return nil, nil }

// Once a run applies every migration, Run reads the boot snapshot and inserts each project's
// visibility into events.project_visibility as a snapshot row (is_snapshot 1), in one insert after
// the migrations, and logs SnapshotLine with the count. A snapshot read that fails, and an insert
// ClickHouse refuses, are each a failed run of the snapshot alone: SnapshotFailedLine, never
// FailedLine, which says the migrations did not all apply, and the run again after retry, the
// migrations and the read with it. Controls: the first read fails and the first insert is refused,
// so a Run that stopped at either would log no SnapshotLine and insert no row.
//
//nolint:paralleltest // it reads Run's lines through the process's default logger.
func TestRunStoresTheBootSnapshotAfterTheMigrations(t *testing.T) {
	var logged logtest.Recorder
	logtest.SetDefault(t, &logged)
	fake := &fakeClickHouse{failAt: "INSERT INTO events.project_visibility (", failures: 1}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	var reads atomic.Int32
	snapshot := func(context.Context) ([]Visibility, error) {
		if reads.Add(1) == 1 {
			return nil, errors.New("the test's first read fails")
		}
		return []Visibility{{Project: "PB", Visibility: "public", EventID: 7, Repositories: []string{"acme/pub", "acme/pub-old"}}, {Project: "PV", Visibility: "private", EventID: 0}}, nil
	}
	clk := clocktest.New(time.Unix(0, 0))
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(t.Context(), Config{URL: server.URL, Schema: Login{User: "legion_schema"}}, fake.lock, snapshot, clk, time.Hour)
	}()
	for range 2 {
		due := clk.Now().Add(time.Hour)
		clk.AwaitArmedAt(t, "the snapshot retry", due)
		clk.Set(due)
	}
	testwait.Receive(t, "Run to return once a run stores the snapshot", done)
	if got := reads.Load(); got != 3 {
		t.Errorf("Run read the snapshot %d times, want 3: after a failed read and after a refused insert, each once", got)
	}
	fake.mu.Lock()
	statements := slices.Clone(fake.statements)
	fake.mu.Unlock()
	want := "INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, repositories) FORMAT JSONEachRow\n" +
		`{"project_key":"PB","visibility":"public","event_id":7,"is_snapshot":1,"repositories":["acme/pub","acme/pub-old"]}` + "\n" +
		`{"project_key":"PV","visibility":"private","event_id":0,"is_snapshot":1,"repositories":[]}` + "\n"
	if last := statements[len(statements)-1]; last != want {
		t.Errorf("Run's last statement is %q, want the snapshot's insert %q", last, want)
	}
	recorded := map[string]int{}
	var projects int64
	for _, record := range logged.Records() {
		recorded[record.Message]++
		if record.Message == SnapshotLine {
			record.Attrs(func(attr slog.Attr) bool {
				if attr.Key == "projects" {
					projects = attr.Value.Int64()
				}
				return true
			})
		}
	}
	if recorded[SnapshotFailedLine] != 2 || recorded[FailedLine] != 0 || recorded[SnapshotLine] != 1 || projects != 2 {
		t.Errorf("Run logged %d SnapshotFailedLine, %d FailedLine, %d SnapshotLine with projects=%d; want 2, 0, 1 and 2",
			recorded[SnapshotFailedLine], recorded[FailedLine], recorded[SnapshotLine], projects)
	}
}

// A refused statement's error carries ClickHouse's exception code.
func TestAClickHouseRefusalCarriesItsExceptionCode(t *testing.T) {
	t.Parallel()
	fake := &fakeClickHouse{failAt: "SELECT 1", failures: 1}
	err := startFake(t, fake).Exec(context.Background(), "SELECT 1")
	var refused *Error
	if !errors.As(err, &refused) || refused.Code != 999 || !IsCode(err, 999) || IsCode(err, 1) {
		t.Fatalf("Exec of a refused statement = %v, want an *Error with exception 999", err)
	}
}

// A client made for one address sends every statement there, whatever its URL's host resolves
// to: here a reserved name that resolves to nothing. The control: the plain client of the same URL
// reaches no server.
func TestAClientAtAnAddressSendsEveryStatementThere(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		fmt.Fprint(w, "1\n")
	}))
	t.Cleanup(server.Close)
	_, port, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	base := "http://replica.example.invalid:" + port
	client := NewClientAt(base, Login{User: "job"}, "127.0.0.1")
	for range 3 {
		if answer, err := client.Query(context.Background(), "SELECT 1"); err != nil || answer != "1\n" {
			t.Fatalf("Query through the client at 127.0.0.1 = %q, %v", answer, err)
		}
	}
	if asked.Load() != 3 {
		t.Fatalf("the server took %d statements, want 3", asked.Load())
	}
	if _, err := NewClient(base, Login{User: "job"}).Query(context.Background(), "SELECT 1"); err == nil {
		t.Fatal("control: the plain client reached a server through a name that resolves to nothing")
	}
}

// readerFile is the part of the reader's configuration the deployment and the store's tests rely
// on.
type readerFile struct {
	Input struct {
		Broker struct {
			Inputs []struct {
				NATS struct {
					Stream  string `yaml:"stream"`
					Durable string `yaml:"durable"`
					Bind    bool   `yaml:"bind"`
				} `yaml:"nats_jetstream"`
				Processors []struct {
					Mapping string `yaml:"mapping"`
				} `yaml:"processors"`
			} `yaml:"inputs"`
		} `yaml:"broker"`
	} `yaml:"input"`
	Output struct {
		SQLInsert struct {
			Driver      string   `yaml:"driver"`
			DSN         string   `yaml:"dsn"`
			Table       string   `yaml:"table"`
			Columns     []string `yaml:"columns"`
			MaxInFlight int      `yaml:"max_in_flight"`
		} `yaml:"sql_insert"`
	} `yaml:"output"`
}

// readerVariables are the environment variables each form of the reader's configuration reads, as
// its header, REFERENCE.md and the deployment name them.
var readerVariables = map[string][]string{
	"ReaderConfig": {
		"LEGION_READER_CLICKHOUSE_ADDRESS",
		"LEGION_READER_CLICKHOUSE_PASSWORD",
		"LEGION_READER_CLICKHOUSE_USER",
		"LEGION_READER_HTTP_ADDRESS",
		"LEGION_READER_NATS_PASSWORD",
		"LEGION_READER_NATS_URLS",
		"LEGION_READER_NATS_USER",
	},
	"ReaderNkeyConfig": {
		"LEGION_READER_CLICKHOUSE_ADDRESS",
		"LEGION_READER_CLICKHOUSE_PASSWORD",
		"LEGION_READER_CLICKHOUSE_USER",
		"LEGION_READER_HTTP_ADDRESS",
		"LEGION_READER_NATS_NKEY_FILE",
		"LEGION_READER_NATS_URLS",
	},
}

// Each form of the reader's configuration binds the two durables as they are, tags each message
// with its stream, and inserts one batch at a time into events.bus_in's three columns, each insert
// bounded above the 2.5 s a test holds it; and it reads exactly the environment variables the
// deployment sets for that form.
func TestTheReaderConfigBindsBothDurablesAndInsertsIntoBusIn(t *testing.T) {
	t.Parallel()
	for name, config := range map[string][]byte{"ReaderConfig": ReaderConfig, "ReaderNkeyConfig": ReaderNkeyConfig} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var file readerFile
			if err := yaml.Unmarshal(config, &file); err != nil {
				t.Fatalf("the reader's configuration is not YAML: %v", err)
			}
			bound := map[string]string{}
			for _, input := range file.Input.Broker.Inputs {
				stream := input.NATS.Stream
				bound[stream] = input.NATS.Durable
				if !input.NATS.Bind {
					t.Errorf("the input of %s does not bind its durable, so it would make one", stream)
				}
				if want := `meta legion_stream = "` + stream + `"`; len(input.Processors) != 1 || input.Processors[0].Mapping != want {
					t.Errorf("the input of %s tags its messages with %+v, want %q", stream, input.Processors, want)
				}
			}
			if want := map[string]string{"ENVOY_NOTIFICATIONS": "clickhouse-notifications", "ENVOY_CI_EVENTS": "clickhouse-ci"}; !maps.Equal(bound, want) {
				t.Errorf("the reader binds %v, want %v", bound, want)
			}
			insert := file.Output.SQLInsert
			if insert.Driver != "clickhouse" || insert.Table != "events.bus_in" || !slices.Equal(insert.Columns, []string{"stream", "subject", "body"}) || insert.MaxInFlight != 1 {
				t.Errorf("the reader's output is %+v, want driver clickhouse, events.bus_in (stream, subject, body), one insert at a time", insert)
			}
			match := regexp.MustCompile(`[?&]read_timeout=([^&]+)`).FindStringSubmatch(insert.DSN)
			if match == nil {
				t.Fatalf("the reader's DSN %q sets no read_timeout, so clickhouse-go's 300 s default bounds an insert unsaid", insert.DSN)
			}
			if bound, err := time.ParseDuration(match[1]); err != nil || bound <= 2500*time.Millisecond {
				t.Errorf("the reader's read_timeout is %q (%v), want a duration above the 2.5 s a test holds an insert", match[1], err)
			}
			var read []string
			for _, variable := range regexp.MustCompile(`\$\{([A-Za-z0-9_.]+)`).FindAllStringSubmatch(string(config), -1) {
				if !slices.Contains(read, variable[1]) {
					read = append(read, variable[1])
				}
			}
			slices.Sort(read)
			if !slices.Equal(read, readerVariables[name]) {
				t.Errorf("the reader's configuration reads %v, want %v", read, readerVariables[name])
			}
		})
	}
}

// ReaderNkeyConfig is ReaderConfig but for each input's auth block: ReaderConfig's names the NATS
// user and password, ReaderNkeyConfig's the nkey seed's file alone, since Redpanda Connect refuses
// a block that sets both forms or whose user and password are both empty. Every other value of
// the two is the same, and no line of ReaderNkeyConfig, its header's included, names the user or
// the password variable.
func TestTheNkeyConfigDiffersFromTheReaderConfigOnlyInEachInputsAuth(t *testing.T) {
	t.Parallel()
	wantAuth := map[string]map[string]any{
		"ReaderConfig":     {"user": "${LEGION_READER_NATS_USER}", "password": "${LEGION_READER_NATS_PASSWORD}"},
		"ReaderNkeyConfig": {"nkey_file": "${LEGION_READER_NATS_NKEY_FILE}"},
	}
	rest := map[string]map[string]any{}
	for name, config := range map[string][]byte{"ReaderConfig": ReaderConfig, "ReaderNkeyConfig": ReaderNkeyConfig} {
		var file map[string]any
		if err := yaml.Unmarshal(config, &file); err != nil {
			t.Fatalf("%s is not YAML: %v", name, err)
		}
		inputs, _ := file["input"].(map[string]any)["broker"].(map[string]any)["inputs"].([]any)
		if len(inputs) != 2 {
			t.Fatalf("%s has %d inputs, want the two durables'", name, len(inputs))
		}
		for _, input := range inputs {
			nats := input.(map[string]any)["nats_jetstream"].(map[string]any)
			if !maps.Equal(nats["auth"].(map[string]any), wantAuth[name]) {
				t.Errorf("%s's input of %v authenticates with %v, want %v", name, nats["stream"], nats["auth"], wantAuth[name])
			}
			delete(nats, "auth")
		}
		rest[name] = file
	}
	if !reflect.DeepEqual(rest["ReaderConfig"], rest["ReaderNkeyConfig"]) {
		t.Errorf("ReaderNkeyConfig differs from ReaderConfig outside the inputs' auth blocks:\nReaderConfig:     %v\nReaderNkeyConfig: %v", rest["ReaderConfig"], rest["ReaderNkeyConfig"])
	}
	for _, variable := range []string{"LEGION_READER_NATS_USER", "LEGION_READER_NATS_PASSWORD"} {
		if strings.Contains(string(ReaderNkeyConfig), variable) {
			t.Errorf("ReaderNkeyConfig names %s, which it does not read", variable)
		}
	}
}

// The schema's roles are the ones RoleReader, RoleDispatchReader and RoleBusWriter name, all made
// by the first migration, and RoleBusWriter holds exactly BusWriterGrants: a deployment grants its
// users these names and, for the reader's, may grant it BusWriterGrants directly, so a migration
// that makes, renames or drops a role, or grants or revokes RoleBusWriter anything, fails here
// until the exported values follow it. A migration may change the settings of a role SchemaGrants
// holds ALTER ROLE on, and of no other, since the schema login can alter no other.
func TestTheMigrationsMakeTheThreeRolesAndGrantTheBusWriterExactlyBusWriterGrants(t *testing.T) {
	t.Parallel()
	migrations, err := embeddedSchema()
	if err != nil || len(migrations) == 0 {
		t.Fatalf("load the embedded schema: %d migrations, %v", len(migrations), err)
	}
	createRole := regexp.MustCompile(`^CREATE ROLE IF NOT EXISTS (\w+) ON CLUSTER events\b`)
	alterRole := regexp.MustCompile(`^ALTER ROLE (.+?) ON CLUSTER events (?:ADD|MODIFY) SETTINGS\b`)
	grant := regexp.MustCompile(`^GRANT ON CLUSTER events (.+?) ON (\S+) TO (.+?)( WITH GRANT OPTION)?$`)
	namesRole := regexp.MustCompile(`\bROLE\b`)
	namesBusWriter := regexp.MustCompile(`\b` + RoleBusWriter + `\b`)
	var alterable []string
	for _, g := range SchemaGrants {
		if g.Privileges == "ALTER ROLE" {
			alterable = append(alterable, g.On)
		}
	}
	var made []string
	var busWriter []Grant
	for index, migration := range migrations {
		statements, err := Statements(migration.SQL)
		if err != nil {
			t.Fatalf("split %s: %v", migration.Name, err)
		}
		for _, statement := range statements {
			code := statementCode(statement)
			if match := createRole.FindStringSubmatch(code); match != nil {
				if index != 0 {
					t.Errorf("%s makes the role %s; every role is the first migration's", migration.Name, match[1])
				}
				made = append(made, match[1])
				continue
			}
			if match := alterRole.FindStringSubmatch(code); match != nil {
				for _, role := range strings.Split(match[1], ", ") {
					if !slices.Contains(alterable, role) {
						t.Errorf("%s changes the settings of %s, which SchemaGrants holds no ALTER ROLE on: %s", migration.Name, role, code)
					}
				}
				continue
			}
			if namesRole.MatchString(code) {
				t.Errorf("%s changes a role outside a CREATE ROLE or an ALTER ROLE of settings this test reads: %s", migration.Name, code)
			}
			if !namesBusWriter.MatchString(code) {
				continue
			}
			match := grant.FindStringSubmatch(code)
			if match == nil || !slices.Contains(strings.Split(match[3], ", "), RoleBusWriter) {
				t.Errorf("%s names %s in a statement that is no grant to it this test reads: %s", migration.Name, RoleBusWriter, code)
				continue
			}
			busWriter = append(busWriter, Grant{Privileges: match[1], On: match[2], GrantOption: match[4] != ""})
		}
	}
	if want := []string{RoleReader, RoleDispatchReader, RoleBusWriter}; !slices.Equal(made, want) {
		t.Errorf("the migrations make the roles %v, want %v", made, want)
	}
	if !slices.Equal(busWriter, BusWriterGrants) {
		t.Errorf("the migrations grant %s %+v, want BusWriterGrants %+v", RoleBusWriter, busWriter, BusWriterGrants)
	}
}

// statementCode is statement without its comment lines, its words separated by one space each.
func statementCode(statement string) string {
	var code []string
	for line := range strings.Lines(statement) {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			code = append(code, line)
		}
	}
	return strings.Join(strings.Fields(strings.Join(code, " ")), " ")
}
