package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The embedded set passes every check pgmigrate.Load makes, the libpg_query parse LoadBuilt
// leaves out included, so the set the runner reads at boot is one the loader takes whole.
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
		text, err := render(migration.SQL, "legion_nats")
		if err != nil {
			t.Errorf("%s: %v", migration.Name, err)
			continue
		}
		if strings.Contains(text, collectionToken) {
			t.Errorf("%s still holds %s after the fill", migration.Name, collectionToken)
		}
		statements, err := Statements(text)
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

// A file whose token is not the collection's is refused rather than sent with the token in it.
func TestRenderRefusesATokenItDoesNotFill(t *testing.T) {
	t.Parallel()
	if _, err := render("ENGINE = NATS({{nats_collection}})", "legion_nats"); err != nil {
		t.Fatalf("render of the collection's token: %v", err)
	}
	if text, err := render("ENGINE = NATS({{nats_servers}})", "legion_nats"); err == nil {
		t.Fatalf("render of another token = %q, want a refusal", text)
	}
}

// fakeClickHouse answers the runner's statements as a ClickHouse whose version table holds
// recorded, and records each statement and whether the runner's lock was held when it came.
type fakeClickHouse struct {
	mu         sync.Mutex
	recorded   string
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
	}
}

// lock is a Lock that marks the fake's lock held around fn.
func (f *fakeClickHouse) lock(ctx context.Context, fn func(context.Context) error) error {
	f.mu.Lock()
	f.held = true
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.held = false
		f.mu.Unlock()
	}()
	return fn(ctx)
}

func startFake(t *testing.T, fake *fakeClickHouse) *Client {
	t.Helper()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return NewClient(server.URL, Login{User: "legion_schema", Password: "secret"})
}

// Every statement of a run, the version table's own and the read of the recorded versions
// included, goes while the lock is held, and each migration's statements go in order before its
// version is recorded, migration by migration in version order. Control: a runner that read the
// versions before it took the lock would send that read unlocked, which the first check fails on.
func TestMigrateSendsEveryStatementWhileTheLockIsHeld(t *testing.T) {
	t.Parallel()
	fake := &fakeClickHouse{}
	applied, err := Migrate(context.Background(), startFake(t, fake), fake.lock, "legion_nats")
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
		statements, err := Statements(strings.ReplaceAll(migration.SQL, collectionToken, "legion_nats"))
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
// a message that names the version and offers no drop of the store. Control: pgmigrate's own
// message for the same refusal, which the error wraps, offers the drop, so the last check can fail.
func TestMigrateAppliesNothingRecordedAndRefusesAnotherFilesVersion(t *testing.T) {
	t.Parallel()
	migrations, _ := embeddedSchema()
	current := &fakeClickHouse{recorded: recordedRows(migrations, func(m pgmigrate.Migration) string { return m.Checksum })}
	applied, err := Migrate(context.Background(), startFake(t, current), current.lock, "legion_nats")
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
	applied, err = Migrate(context.Background(), startFake(t, other), other.lock, "legion_nats")
	if !pgmigrate.IsRefusal(err) || len(applied) != 0 {
		t.Fatalf("Migrate over another text of version %d = %v, %v; want a refusal and nothing applied", first, applied, err)
	}
	if len(other.statements) != 2 {
		t.Errorf("a refused run was sent %d statements, want the version table and the read alone", len(other.statements))
	}
	if message := err.Error(); !strings.Contains(message, "version "+strconv.Itoa(first)) || strings.Contains(message, "drop") || strings.Contains(message, "reset") {
		t.Errorf("the refusal says %q; want version %d named and no drop or reset of the store offered", message, first)
	}
	if wrapped := errors.Unwrap(err); wrapped == nil || !strings.Contains(wrapped.Error(), "drop it") {
		t.Errorf("control: pgmigrate's own refusal, %v, offers no drop, so the check above could not fail", wrapped)
	}
}

// A collection name that is not one a statement can hold unquoted is refused before the lock.
func TestMigrateRefusesACollectionItCannotWriteUnquoted(t *testing.T) {
	t.Parallel()
	fake := &fakeClickHouse{}
	if _, err := Migrate(context.Background(), startFake(t, fake), fake.lock, "legion_nats) SETTINGS x = (1"); err == nil {
		t.Fatal("Migrate took a collection name that closes the engine's arguments")
	}
	if len(fake.statements) != 0 {
		t.Errorf("a refused collection still sent %q", fake.statements)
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
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(context.Background(), Config{URL: server.URL, Schema: Login{User: "legion_schema"}, NATSCollection: "legion_nats"}, fake.lock, clock.Real(), time.Millisecond)
	}()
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
	fake := &fakeClickHouse{failAt: "CREATE TABLE IF NOT EXISTS events.bus", failures: 1 << 30}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(ctx, Config{URL: server.URL, Schema: Login{User: "legion_schema"}, NATSCollection: "legion_nats"}, fake.lock, clock.Real(), time.Hour)
	}()
	testwait.Until(t, "Run's first run to fail", func() (int, bool) {
		fake.mu.Lock()
		defer fake.mu.Unlock()
		return len(fake.statements), len(fake.statements) >= 3
	})
	cancel()
	testwait.Receive(t, "Run to return once its context ended", done)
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
