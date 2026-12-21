package store

import (
	"context"
	"log/slog"
	neturl "net/url"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Every session Dispatch opens on its database runs with JIT off (sessionSettings says why): the
// shared pool, before and after the reset the migration runner gives a connection; each pool
// Pool.separate opens and the connections Listener and Dedicated hand out; a pool or a connection
// opened from Pool.Config or from a pooled connection's own configuration, as the server process
// registry's pool, the migration runner's lock watch and the tests' own pools are; and the
// connections of CheckVersions. The database is given jit = on as its own default
// first, so a session that does not send the setting reads on whatever the server's default is,
// and the control, a plain connection to the same database, must read on: a row that reads off
// then reads what Dispatch sent.
func TestEverySessionDispatchOpensRunsWithJITOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, url := migratedToOne(t)
	if _, err := store.Pool.Exec(ctx, `do $$ begin execute format('alter database %I set jit = on', current_database()); end $$`); err != nil {
		t.Fatalf("make jit = on the database's own default: %v", err)
	}
	type querier func(ctx context.Context, sql string, args ...any) pgx.Row
	read := func(t *testing.T, name, want string, query querier) {
		t.Helper()
		var jit string
		if err := query(ctx, "show jit").Scan(&jit); err != nil {
			t.Fatalf("%s: show jit: %v", name, err)
		}
		if jit != want {
			t.Errorf("%s reads jit = %q, want %s", name, jit, want)
		}
	}

	plain, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("control: connect without Dispatch's settings: %v", err)
	}
	t.Cleanup(func() { plain.Close(context.Background()) })
	read(t, "control: a plain connection to the database", "on", plain.QueryRow)
	if t.Failed() {
		t.FailNow()
	}

	off := func(name string, query querier) {
		t.Helper()
		read(t, name, "off", query)
	}
	separate := func(name string, open func() (*pgxpool.Pool, error)) {
		t.Helper()
		pool, err := open()
		if err != nil {
			t.Fatalf("open the %s pool: %v", name, err)
		}
		off("the "+name+" pool", pool.QueryRow)
	}

	off("the shared pool", store.Pool.QueryRow)
	conn, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a shared connection: %v", err)
	}
	if err := pgmigrate.ResetSession(ctx, conn.Conn()); err != nil {
		conn.Release()
		t.Fatalf("reset the session as the migration runner does: %v", err)
	}
	off("a shared connection after discard all", conn.QueryRow)
	watch, err := pgx.ConnectConfig(ctx, conn.Conn().Config())
	conn.Release()
	if err != nil {
		t.Fatalf("connect from a pooled connection's configuration: %v", err)
	}
	t.Cleanup(func() { watch.Close(context.Background()) })
	off("a connection opened from a pooled connection's configuration", watch.QueryRow)

	separate("document rooms", store.Pool.Rooms)
	separate("document room appends", store.Pool.RoomAppends)
	separate("document compaction", store.Pool.Compaction)
	separate("event horizon", store.Pool.Horizon)
	separate("health", store.Pool.healthPool)
	func() {
		callers, err := store.Pool.Leases()
		if err != nil {
			t.Fatalf("open the loop leases pool: %v", err)
		}
		leases, err := callers.For("session settings test")
		if err != nil {
			t.Fatalf("reserve a connection of the loop leases pool: %v", err)
		}
		leaseConn, err := leases.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a connection of the loop leases pool: %v", err)
		}
		defer leaseConn.Release()
		off("the loop leases pool", leaseConn.QueryRow)
	}()
	outbox, err := store.Pool.Outbox()
	if err != nil {
		t.Fatalf("open the events outbox pool: %v", err)
	}
	off("the events outbox pool", outbox.QueryRow)
	trees, err := store.Pool.TextTrees()
	if err != nil {
		t.Fatalf("open the display tree fill pool: %v", err)
	}
	off("the display tree fill pool", trees.QueryRow)

	listener, err := store.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open a listener connection: %v", err)
	}
	t.Cleanup(func() { listener.Close(context.Background()) })
	off("a listener connection", listener.QueryRow)
	dedicated, err := store.Pool.Dedicated(ctx, "session settings test")
	if err != nil {
		t.Fatalf("open a dedicated connection: %v", err)
	}
	t.Cleanup(func() { dedicated.Close(context.Background()) })
	off("a dedicated connection", dedicated.QueryRow)

	copied, err := pgxpool.NewWithConfig(ctx, store.Pool.Config())
	if err != nil {
		t.Fatalf("open a pool from Pool.Config: %v", err)
	}
	t.Cleanup(copied.Close)
	off("a pool opened from Pool.Config", copied.QueryRow)

	// CheckVersions' own connection, read from the database's side with no hook in Dispatch: the
	// version table it reads is put behind a view, under the same name, whose filter refuses a
	// session whose jit is not off. CheckVersions finds the table by information_schema.columns,
	// which lists a view's columns too, and reads it in its read-only transaction, so the read
	// answers only on a session that runs with jit = off. The control: the plain connection's read
	// of the same view is refused. The table is put back after the check.
	swap := []string{
		`create function session_settings_test_jit_off() returns boolean language plpgsql volatile as $$
		begin
			if current_setting('jit') <> 'off' then
				raise exception 'this session runs with jit = %', current_setting('jit');
			end if;
			return true;
		end $$`,
		`alter table ` + versionTable + ` rename to session_settings_test_versions`,
		`create view ` + versionTable + ` as select * from session_settings_test_versions where session_settings_test_jit_off()`,
	}
	back := []string{
		`drop view ` + versionTable,
		`alter table session_settings_test_versions rename to ` + versionTable,
		`drop function session_settings_test_jit_off()`,
	}
	for _, statement := range swap {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("put %s behind a view that refuses jit: %v", versionTable, err)
		}
	}
	var versions int
	if err := plain.QueryRow(ctx, `select count(*) from `+versionTable).Scan(&versions); err == nil || !strings.Contains(err.Error(), "this session runs with jit = on") {
		t.Errorf("control: a plain connection's read of the view answered %d rows and error %v, want the view's refusal of jit = on: else the row below tests nothing", versions, err)
	}
	if _, err := CheckVersions(ctx, url); err != nil {
		t.Errorf("CheckVersions' own connection does not run with jit = off: %v", err)
	}
	for _, statement := range back {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("put %s back: %v", versionTable, err)
		}
	}

	// The setting replaces what the connection string asks for the same name.
	asking, err := neturl.Parse(url)
	if err != nil {
		t.Fatalf("parse the database's URL: %v", err)
	}
	query := asking.Query()
	query.Set("jit", "on")
	asking.RawQuery = query.Encode()
	asked, err := ConnConfig(asking.String())
	if err != nil {
		t.Fatalf("ConnConfig of a connection string asking jit = on: %v", err)
	}
	if got := asked.RuntimeParams["jit"]; got != "off" {
		t.Errorf("a connection string asking jit = on leaves %q in the startup parameters, want off", got)
	}
}

// Every session a store opens on its database declares the schema version the store was opened
// with (WithSchemaVersion) and carries the line the storage guard's refusals write (WithGuardLog):
// each way the store opens to its database (everyStorePath), the shared pool before and after the
// migration runner's reset, the separate pools, the leases connection, Listener's and Dedicated's
// connections and what Pool.Config and a pooled connection's configuration open, reads
// dispatch.schema_version as 20, and a statement that ends with the guard's SQLSTATE through it
// writes one GuardRefusedSchema line. A migration the runner applies reads it as 20 too. The
// control, a plain connection to the same database, declares none and writes no line.
//
// Negative control: the compaction pool opened without the declaration and the tracer fails the
// row at "the document compaction pool".
func TestEverySessionDispatchOpensDeclaresItsSchemaVersion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	admin := adminDatabaseURL(t)
	url := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
	records := &logtest.Recorder{}
	store, err := Open(ctx, url, WithSchemaVersion(20), WithGuardLog(slog.New(records), guardLogRevision))
	if err != nil {
		t.Fatalf("open the store at version 20: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the store at version 20 to come back, so the pool closes", store.Pool.Close)
	})
	const declared = `select coalesce(current_setting('` + SchemaVersionSetting + `', true), 'none')`
	const refusal = `do $$ begin raise exception 'refused' using errcode = '` + StorageGuardRefused + `', table = 'session_settings_test'; end $$`
	read := func(name string, session storeSession, want string, lines int) {
		t.Helper()
		var version string
		if err := session.QueryRow(ctx, declared).Scan(&version); err != nil {
			t.Fatalf("%s: read %s: %v", name, SchemaVersionSetting, err)
		}
		if version != want {
			t.Errorf("%s declares %s = %s, want %s", name, SchemaVersionSetting, version, want)
		}
		before := len(guardLines(records))
		if _, err := session.Exec(ctx, refusal); !refusedBy(err, "session_settings_test") {
			t.Fatalf("%s: a statement raising %s answered %v", name, StorageGuardRefused, err)
		}
		if written := guardLines(records)[before:]; len(written) != lines || (lines == 1 && written[0].table != "session_settings_test") {
			t.Errorf("%s wrote %+v for a statement the guard's SQLSTATE ended, want %d %s line(s) naming session_settings_test", name, written, lines, GuardRefusedSchema)
		}
	}

	plain, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("control: connect without Dispatch's settings: %v", err)
	}
	t.Cleanup(func() { plain.Close(context.Background()) })
	read("control: a plain connection to the database", plain, "none", 0)
	if t.Failed() {
		t.FailNow()
	}

	for _, path := range everyStorePath(t, ctx, store) {
		read(path.name, path.session, "20", 1)
	}
	runner := fstest.MapFS{"migrations/0001_declared.up.sql": {Data: []byte(`create table declared as ` + declared + ` as version`)}}
	if err := store.migrate(ctx, runner); err != nil {
		t.Fatalf("apply a migration that reads the declared version: %v", err)
	}
	var version string
	if err := plain.QueryRow(ctx, `select version from declared`).Scan(&version); err != nil || version != "20" {
		t.Errorf("a migration the runner applied read %s = %q (%v), want 20", SchemaVersionSetting, version, err)
	}
}
