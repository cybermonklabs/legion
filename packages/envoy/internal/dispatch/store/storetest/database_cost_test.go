package storetest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testdbcost"
)

// spanLines is every line the recorder of a test binary wrote under dir (testdbcost's files,
// <exec row>-<pid>.jsonl), each as its JSON object.
func spanLines(t *testing.T, dir string) []map[string]any {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		t.Fatalf("list the span files: %v", err)
	}
	var lines []map[string]any
	for _, file := range files {
		f, err := os.Open(file)
		if err != nil {
			t.Fatalf("open %s: %v", file, err)
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 1<<16), 1<<20)
		for scanner.Scan() {
			var line map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
				t.Fatalf("%s holds a line that is no JSON object (%v): %s", file, err, scanner.Bytes())
			}
			lines = append(lines, line)
		}
		err = scanner.Err()
		f.Close()
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
	}
	return lines
}

// spanOf is the first of lines of kind and key whose db attribute is db, with its attributes.
func spanOf(lines []map[string]any, kind, key, db string) (line, attrs map[string]any, found bool) {
	for _, line := range lines {
		attrs, _ := line["attrs"].(map[string]any)
		if line["kind"] == kind && line["key"] == key && attrs["db"] == db {
			return line, attrs, true
		}
	}
	return nil, nil, false
}

// databaseOf is the database databaseURL names.
func databaseOf(t testing.TB, databaseURL string) string {
	t.Helper()
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal("a database URL of the harness does not parse")
	}
	return config.Database
}

// spansTemplateKey is the key of the template TestTheHarnessRecordsASpanForEachDatabaseItMakes
// makes through OpenFrom.
const spansTemplateKey = "the spans' template (TestTheHarnessRecordsASpanForEachDatabaseItMakes)"

// Each helper of the harness records the span of the database it makes (packages/envoy/testdbcost),
// as database-cost.md's reader reads them: a clone's create from its template, Empty's create from
// template1, OpenFrom's migrate as a prepare span of the template inside the template's own create
// span, and testdb.DatabaseOn's create and, in its test's cleanup, its drop.
// The spans of a test's own database name the test; those of a template, which no test owns, name
// none.
func TestTheHarnessRecordsASpanForEachDatabaseItMakes(t *testing.T) {
	// Not parallel: testdbcost.Divert moves the process's span lines into this test's directory with
	// t.Setenv, and copies them into the binary's record at the test's end.
	dir := testdbcost.Divert(t)
	// Runs after the cleanups of the databases below, which start their drops, and before Divert's
	// cleanups copy and remove dir, so each drop's span is in the record.
	testcleanup.Add(t, func() { WaitForDrops(t) })
	empty := databaseOf(t, Empty(t))
	clone := Open(t).Pool.Config().ConnConfig.Database
	const waited = 200 * time.Millisecond
	var template string
	fromTemplate := OpenFrom(t, spansTemplateKey, func(databaseURL string) error {
		template = databaseOf(t, databaseURL)
		time.Sleep(waited)
		return nil
	}).Pool.Config().ConnConfig.Database
	var own string
	t.Run("DatabaseOn", func(t *testing.T) {
		own = databaseOf(t, testdb.DatabaseOn(t, databaseURL(shared.server, "postgres"), "", "storetest_spans"))
	})
	lines := spanLines(t, dir)
	for _, want := range []struct {
		kind, key, db, test string
		attrs               map[string]any
	}{
		{"create", "storetest.Empty", empty, t.Name(), map[string]any{"database": "test", "from": "empty"}},
		{"create", "storetest.clone", clone, t.Name(), map[string]any{"database": "test", "from": "template"}},
		{"create", "storetest.clone", fromTemplate, t.Name(), map[string]any{"database": "test", "from": "template"}},
		{"create", "storetest.makeTemplate", template, "", map[string]any{"database": "template", "from": "empty"}},
		{"prepare", "storetest.OpenFrom", template, "", map[string]any{"database": "template"}},
		{"create", "testdb.DatabaseOn", own, t.Name() + "/DatabaseOn", map[string]any{"database": "test", "from": "empty"}},
		{"drop", "testdb.DatabaseOn", own, t.Name() + "/DatabaseOn", map[string]any{"database": "test"}},
	} {
		line, attrs, ok := spanOf(lines, want.kind, want.key, want.db)
		if !ok {
			t.Errorf("no %s span of key %s for %s among the %d lines written", want.kind, want.key, want.db, len(lines))
			continue
		}
		if line["test"] != want.test || line["error"] != false {
			t.Errorf("%s span of %s for %s: test %v, error %v; want test %q and no error", want.kind, want.key, want.db, line["test"], line["error"], want.test)
		}
		for name, value := range want.attrs {
			if attrs[name] != value {
				t.Errorf("%s span of %s for %s: %s = %v, want %v", want.kind, want.key, want.db, name, attrs[name], value)
			}
		}
		if want.kind == "create" || want.kind == "drop" {
			requireStatementOutcome(t, line, want.kind, true, "")
		}
	}
	if line, _, ok := spanOf(lines, "prepare", "storetest.OpenFrom", template); ok {
		if seconds, _ := line["seconds"].(float64); seconds < waited.Seconds() {
			t.Errorf("the prepare span took %gs, less than the %s its callback waited", seconds, waited)
		}
	}
}

// storeRunsChildEnv runs TestAStoreMigrationIsRecordedWithNoRegistrationChild when set.
const storeRunsChildEnv = "STORETEST_STORE_RUNS_CHILD"

// storeRunsChildTimeout is the child's -timeout: an empty database's migration with room to spare.
const storeRunsChildTimeout = 3 * time.Minute

// storeRunsDatabase is the line in which the child names the database it migrated.
var storeRunsDatabase = regexp.MustCompile(`storetest store runs: (\S+)`)

// A test binary that links testdbcost and starts with its directory set records each migration a
// store applies in it, with no registration of the test's own: testdbcost's init sets the
// migrationtime observer, to which pgmigrate's Report points report each migration. The child, a
// copy of this binary started with the directory set, migrates an empty database through the
// store's runner and names it; its file holds its open line and a migrate span of key "store" for
// each migration, on that database, in version order and none failed.
func TestAStoreMigrationIsRecordedWithNoRegistration(t *testing.T) {
	// Not parallel: it waits for a copy of the binary that migrates a database of its own.
	if os.Getenv(storeRunsChildEnv) != "" {
		t.Skip("the child runs TestAStoreMigrationIsRecordedWithNoRegistrationChild alone")
	}
	ready(t)
	dir := t.TempDir()
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], storeRunsChildTimeout, "^TestAStoreMigrationIsRecordedWithNoRegistrationChild$",
		"DATABASE_COST_DIR="+dir, storeRunsChildEnv+"=1")
	if err != nil {
		t.Fatalf("the child failed: %v\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	match := storeRunsDatabase.FindStringSubmatch(stdout)
	if match == nil {
		t.Fatalf("the child named no database it migrated:\n%s", stdout)
	}
	lines := spanLines(t, dir)
	opened := false
	var versions []float64
	for _, line := range lines {
		attrs, _ := line["attrs"].(map[string]any)
		opened = opened || line["kind"] == "open"
		if line["kind"] != "migrate" || line["key"] != "store" || attrs["db"] != match[1] {
			continue
		}
		if line["error"] != false || attrs["source"] != "store" {
			t.Errorf("store run %v: want source store and no error", line)
		}
		version, _ := attrs["version"].(float64)
		versions = append(versions, version)
	}
	if !opened {
		t.Errorf("the child's file holds no open line among its %d lines", len(lines))
	}
	if len(versions) == 0 {
		t.Fatalf("the child's file holds no store run on %s among its %d lines", match[1], len(lines))
	}
	if !slices.IsSorted(versions) {
		t.Errorf("the store runs on %s are of versions %v, want them in the order the runner applies them", match[1], versions)
	}
	t.Logf("the child recorded %d store runs on %s", len(versions), match[1])
}

// TestAStoreMigrationIsRecordedWithNoRegistrationChild is the child of
// TestAStoreMigrationIsRecordedWithNoRegistration: it migrates an empty database through the
// store's runner, registering nothing, and names the database on its standard output.
func TestAStoreMigrationIsRecordedWithNoRegistrationChild(t *testing.T) {
	// Not parallel: the parent runs it alone, in a copy of the binary.
	if os.Getenv(storeRunsChildEnv) == "" {
		t.Skip("run by TestAStoreMigrationIsRecordedWithNoRegistration, in a copy of this binary")
	}
	databaseURL := Empty(t)
	fmt.Printf("storetest store runs: %s\n", databaseOf(t, databaseURL))
	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the empty database: %v", err)
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the empty database: %v", err)
	}
}

// settingsFilled is the filled template TestTheHarnessChangesNoSettingOfTheServer makes.
var settingsFilled = Filled{
	Key: "the settings' filled template (TestTheHarnessChangesNoSettingOfTheServer)",
	Fill: func(ctx context.Context, database *store.Store) error {
		_, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('SET', 'Settings', 'alice@example.com')`)
		return err
	},
}

// serverSettings is what a login may read of the settings of the whole server: each setting no
// session may change for itself (pg_settings, every context but user) with its value and source;
// every role setting, both server-wide and on any database (pg_db_role_setting); and, where the
// login may run pg_show_all_file_settings, the configuration files' settings (pg_file_settings).
type serverSettings struct {
	settings, roleSettings, fileSettings []string
	filesRead                            bool
}

// readServerSettings reads serverSettings on conn.
func readServerSettings(t *testing.T, conn *pgx.Conn) serverSettings {
	t.Helper()
	ctx := context.Background()
	read := func(query string) []string {
		t.Helper()
		rows, err := conn.Query(ctx, query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return texts
	}
	var reading serverSettings
	reading.settings = read(`select name || '=' || coalesce(setting, '') || ' (' || source || ')' from pg_settings where context <> 'user' order by name`)
	reading.roleSettings = read(`select setdatabase::text || ' ' || setrole::text || ' ' || array_to_string(setconfig, ',')
		from pg_db_role_setting order by setdatabase, setrole`)
	if err := conn.QueryRow(ctx, `select has_function_privilege(current_user, 'pg_show_all_file_settings()', 'EXECUTE')`).Scan(&reading.filesRead); err != nil {
		t.Fatalf("read whether the login may read the configuration files' settings: %v", err)
	}
	if reading.filesRead {
		reading.fileSettings = read(`select coalesce(sourcefile, '') || ':' || coalesce(sourceline::text, '') || ' ' || coalesce(name, '') || '=' ||
			coalesce(setting, '') || ' ' || applied::text || coalesce(' ' || error, '') from pg_file_settings order by 1`)
	}
	return reading
}

// settingsChildEnv selects the settings lifecycle in TestMain, before eager setup or flag parsing.
const settingsChildEnv = "STORETEST_SETTINGS_CHILD"

// settingsCopyRefusal prevents a copy from starting another, even without TestMain in its build.
func settingsCopyRefusal() error {
	if os.Getenv(settingsChildEnv) != "" {
		return fmt.Errorf("this process carries %s: a settings copy starts no copy of itself", settingsChildEnv)
	}
	return nil
}

// settingsChildMain selects a fresh scheme but keeps the real migration and template steps.
// Its -h role exits before testing parses flags, so losing TestMain fails the help proof.
func settingsChildMain(m *testing.M) int {
	if slices.Contains(os.Args[1:], "-h") {
		fmt.Fprintln(os.Stdout, "storetest settings child")
		return 0
	}
	tag := os.Getenv(settingsChildEnv)
	if len(tag) != 16 || strings.Trim(tag, "0123456789abcdef") != "" {
		fmt.Fprintln(os.Stderr, "storetest settings child: expected a fresh 16-hex scheme tag")
		return 2
	}
	openSet.scheme = scheme{
		prefix:     "settings_" + tag + "_",
		buildClass: "storetest settings build " + tag,
		holdClass:  "storetest settings hold " + tag,
	}
	return Main(m)
}

func TestTheSettingsCopyRefusesToStartAnotherCopy(t *testing.T) {
	// Not parallel: the refusal is checked under changes to the process's marker.
	t.Setenv(settingsChildEnv, "")
	if err := settingsCopyRefusal(); err != nil {
		t.Fatalf("a parent was refused: %v", err)
	}
	t.Setenv(settingsChildEnv, "a copy")
	if err := settingsCopyRefusal(); err == nil {
		t.Fatal("a marked copy was allowed to start another copy")
	}
}

func TestTheSettingsCopyRunsItsRoleBeforeTestingReadsHelp(t *testing.T) {
	// Not parallel: starts a copy of this test binary with its marker and -h.
	if err := settingsCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(testwait.Context(t), os.Args[0], "-h")
	cmd.Env = append(os.Environ(), settingsChildEnv+"="+randomHex(t, 8))
	output, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(output)) != "storetest settings child" {
		t.Fatalf("the settings copy did not run its TestMain role under -h: %v\n%s", err, output)
	}
}

// The parent starts a private server, then reads every server and database setting before the
// child's first harness statement and after its exit. The child builds a fresh server template
// with the real migrations, clones it, makes Empty and a filled template and clone, then drops
// every database it made.
func TestTheHarnessChangesNoSettingOfTheServer(t *testing.T) {
	// Not parallel: compares settings of the whole server across a child's complete lifecycle.
	if err := settingsCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	_, set, err := serverFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if !set {
		t.Skip(DatabaseURLEnv + " is unset")
	}
	t.Setenv(DatabaseURLEnv, "")
	raw := testpg.URL(t)
	server, err := url.Parse(raw)
	if err != nil {
		t.Fatal("the server URL does not parse")
	}
	ctx := context.Background()
	reader, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(*server, "postgres")))
	if err != nil {
		t.Fatalf("connect to read the server's settings: %v", err)
	}
	defer reader.Close(ctx)
	before := readServerSettings(t, reader)
	stdout, stderr, childErr := testwait.RunChild(t, os.Args[0], storeRunsChildTimeout,
		"^TestTheHarnessChangesNoSettingOfTheServerChild$", settingsChildEnv+"="+randomHex(t, 8), DatabaseURLEnv+"="+raw)
	after := readServerSettings(t, reader)
	for _, part := range []struct {
		what          string
		before, after []string
	}{
		{"pg_settings (every context but user)", before.settings, after.settings},
		{"pg_db_role_setting of every database and no database", before.roleSettings, after.roleSettings},
		{"pg_file_settings", before.fileSettings, after.fileSettings},
	} {
		if !slices.Equal(part.before, part.after) {
			t.Errorf("%s changed across the harness's lifecycle:\nbefore: %q\nafter:  %q", part.what, part.before, part.after)
		}
	}
	if childErr != nil {
		t.Errorf("the settings lifecycle copy failed: %v\n%s\nstderr:\n%s", childErr, stdout, stderr)
	}
	if !strings.Contains(stdout, "--- PASS: TestTheHarnessChangesNoSettingOfTheServerChild") {
		t.Errorf("the copy did not complete its lifecycle test:\n%s\nstderr:\n%s", stdout, stderr)
	}
	t.Logf("%d server settings and %d role settings read equal before and after; pg_file_settings read: %v (%d rows)",
		len(after.settings), len(after.roleSettings), after.filesRead, len(after.fileSettings))
}

func TestTheHarnessChangesNoSettingOfTheServerChild(t *testing.T) {
	// Not parallel: run alone by the parent's marked copy, after its eager template build.
	if os.Getenv(settingsChildEnv) == "" {
		t.Skip("run only in the settings lifecycle copy")
	}
	ready(t)
	ctx := context.Background()
	reader, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, databaseURL(shared.server, "postgres")))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close(ctx)
	t.Run("a lifecycle", func(t *testing.T) {
		clone := Open(t).Pool.Config().ConnConfig.Database
		Empty(t)
		OpenFilled(t, settingsFilled)
		var jitOff bool
		if err := reader.QueryRow(ctx, `select exists (select from pg_db_role_setting s join pg_database d on d.oid = s.setdatabase
			where d.datname = $1 and s.setrole = 0 and 'jit=off' = any (s.setconfig))`, clone).Scan(&jitOff); err != nil {
			t.Fatalf("read the clone's own settings: %v", err)
		}
		if !jitOff {
			t.Errorf("the clone %s has no database-local jit=off setting", clone)
		}
	})
	templates.Lock()
	for _, key := range []string{openKey, settingsFilled.Key} {
		if entry := templates.byKey[key]; entry != nil && entry.name != "" {
			goDrop(entry.name, true)
		}
		delete(templates.byKey, key)
	}
	templates.Unlock()
	WaitForDrops(t)
}

func TestAFillCloseThatTheServerNeverEndsFailsWithinItsBound(t *testing.T) {
	t.Parallel()
	if got := (endingWriter{}).closeWait(); got != 15*time.Second {
		t.Fatalf("the default close bound is %s, want 15s even under -timeout 0", got)
	}
	if got := (endingWriter{wait: time.Hour}).closeWait(); got != 15*time.Second {
		t.Fatalf("a longer configured bound became %s, want the 15s cap", got)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	type connection struct {
		socket net.Conn
		err    error
	}
	accepted := make(chan connection, 1)
	go func() {
		socket, err := listener.Accept()
		accepted <- connection{socket, err}
	}()
	var dialer net.Dialer
	client, err := dialer.DialContext(testwait.Context(t), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server := testwait.Receive(t, "the stand-in server to accept the close connection", accepted)
	if server.err != nil {
		t.Fatal(server.err)
	}
	defer server.socket.Close()
	received := make(chan error, 1)
	go func() {
		message := make([]byte, len(terminateMessage))
		_, err := io.ReadFull(server.socket, message)
		if err == nil && !slices.Equal(message, terminateMessage) {
			err = fmt.Errorf("the server received %v, want Terminate", message)
		}
		received <- err
		// The test keeps this socket open until its deferred cleanup, after the verdict.
	}()
	const bound = 20 * time.Millisecond
	var closed closedConnections
	writer := endingWriter{socket: client, reader: client, wait: bound, closed: &closed}
	result := make(chan error, 1)
	start := time.Now()
	go func() {
		_, err := writer.Write(terminateMessage)
		result <- err
	}()
	if err := testwait.Receive(t, "the server to receive Terminate without closing its socket", received); err != nil {
		t.Fatal(err)
	}
	err = testwait.Receive(t, "the Fill close to fail at its own bound while the server socket stays open", result)
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("the close returned %v, want its read deadline while the server still holds the socket open", err)
	}
	if elapsed := time.Since(start); elapsed < bound {
		t.Errorf("the close ended after %s, before its %s bound", elapsed, bound)
	}
	if !strings.Contains(err.Error(), client.LocalAddr().String()) || !strings.Contains(err.Error(), client.RemoteAddr().String()) {
		t.Errorf("the failed close does not name its connection: %v", err)
	}
	if !errors.Is(closed.failure(), err) {
		t.Errorf("the Fill's close-error record lost the destructor's failure: %v", closed.failure())
	}
}

// requireStatementOutcome reads the per-physical-statement array, not the helper's error.
func requireStatementOutcome(t *testing.T, line map[string]any, kind string, success bool, state string) {
	t.Helper()
	attrs, _ := line["attrs"].(map[string]any)
	raw, ok := attrs["statements"].([]any)
	if !ok || len(raw) == 0 {
		t.Fatalf("%s span has no statement array: %v", kind, line)
	}
	if attrs["statement"] != "ran" {
		t.Errorf("statement = %v, want ran", attrs["statement"])
	}
	outcome := "created"
	if kind == "drop" {
		outcome = "dropped"
	}
	for i, item := range raw {
		entry, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("statement %d is not an object: %v", i, item)
		}
		start, hasStart := entry["stmt_start"].(float64)
		seconds, hasSeconds := entry["stmt_seconds"].(float64)
		begin, _ := line["start"].(float64)
		duration, _ := line["seconds"].(float64)
		if !hasStart || !hasSeconds || seconds < 0 || start < begin-0.000002 || start+seconds > begin+duration+0.000002 {
			t.Errorf("statement interval is outside its helper: %v", line)
		}
		if i == len(raw)-1 {
			if entry[outcome] != success {
				t.Errorf("%s = %v, want %t", outcome, entry[outcome], success)
			}
			if state != "" && entry["sqlstate"] != state {
				t.Errorf("sqlstate = %v, want %s", entry["sqlstate"], state)
			}
			if success {
				for _, key := range []string{"sqlstate", "pg_file", "pg_line", "pg_routine"} {
					if _, exists := entry[key]; exists {
						t.Errorf("successful statement retained %s: %v", key, entry)
					}
				}
			}
		}
	}
	for _, key := range []string{"created", "dropped", "sqlstate", "pg_file", "pg_line", "pg_routine", "stmt_start", "stmt_seconds"} {
		if _, exists := attrs[key]; exists {
			t.Errorf("%s is duplicated on the helper envelope", key)
		}
	}
}

func TestTheHarnessRecordsAMissingTemplateStatementOutcome(t *testing.T) {
	// Not parallel: testdbcost.Divert changes the process environment.
	ready(t)
	dir := testdbcost.Divert(t)
	testcleanup.Add(t, func() { WaitForDrops(t) })
	name, err := testdb.NewDatabaseName("storetest_outcome")
	if err != nil {
		t.Fatal(err)
	}
	missing, err := testdb.NewDatabaseName("storetest_missing_template")
	if err != nil {
		t.Fatal(err)
	}
	_, fatal := failuresOf(t, func(tb testing.TB) { createTestDatabase(tb, name, missing, nil, nil) })
	if fatal == "" {
		t.Fatal("the missing-template clone did not fail")
	}
	line, _, found := spanOf(spanLines(t, dir), "create", "storetest.clone", name)
	if !found {
		t.Fatal("the refused clone wrote no create span")
	}
	if line["error"] != true {
		t.Errorf("refused clone has helper error %v", line["error"])
	}
	requireStatementOutcome(t, line, "create", false, "3D000")
}

func TestDatabaseOnRecordsNoStatementWhenItsAdminConnectFails(t *testing.T) {
	// Not parallel: testdbcost.Divert changes the process environment.
	dir := testdbcost.Divert(t)
	_, fatal := failuresOf(t, func(tb testing.TB) {
		testdb.DatabaseOn(tb, "postgres://127.0.0.1:1/postgres?sslmode=disable&connect_timeout=1", "", "storetest_no_statement")
	})
	if fatal == "" {
		t.Fatal("the refused admin connection did not fail")
	}
	found := 0
	for _, line := range spanLines(t, dir) {
		if line["kind"] != "create" || line["key"] != "testdb.DatabaseOn" || line["test"] != t.Name() {
			continue
		}
		found++
		attrs, _ := line["attrs"].(map[string]any)
		entries, array := attrs["statements"].([]any)
		if !array || len(entries) != 0 || attrs["statement"] != "not run" || line["error"] != true {
			t.Errorf("admin connect failure is not an empty not-run span: %v", line)
		}
		for _, key := range []string{"created", "dropped", "sqlstate", "pg_file", "pg_line", "pg_routine", "stmt_start", "stmt_seconds"} {
			if _, exists := attrs[key]; exists {
				t.Errorf("admin connect failure established %s: %v", key, line)
			}
		}
	}
	if found != 1 {
		t.Errorf("got %d failed-connect spans, want one", found)
	}
}
