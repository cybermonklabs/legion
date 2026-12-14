package store

import (
	"context"
	"maps"
	neturl "net/url"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// querier is a one-row read on whichever session a row of everySession names.
type querier func(ctx context.Context, sql string, args ...any) pgx.Row

// everySession hands read each session store opens on its database, by a name a failure prints:
// the shared pool, and one of its connections after the reset the migration runner gives a
// connection (discard all) and after reset all; each pool Pool.separate opens and the connections
// Listener and Dedicated hand out; and a pool or a connection opened from Pool.Config or from a
// pooled connection's own configuration, as the server process registry's pool, the migration
// runner's lock watch and the tests' own pools are.
func everySession(t *testing.T, store *Store, read func(name string, query querier)) {
	t.Helper()
	ctx := context.Background()
	separate := func(name string, open func() (*pgxpool.Pool, error)) {
		t.Helper()
		pool, err := open()
		if err != nil {
			t.Fatalf("open the %s pool: %v", name, err)
		}
		read("the "+name+" pool", pool.QueryRow)
	}

	read("the shared pool", store.Pool.QueryRow)
	conn, err := store.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a shared connection: %v", err)
	}
	if err := pgmigrate.ResetSession(ctx, conn.Conn()); err != nil {
		conn.Release()
		t.Fatalf("reset the session as the migration runner does: %v", err)
	}
	read("a shared connection after discard all", conn.QueryRow)
	if _, err := conn.Exec(ctx, "reset all"); err != nil {
		conn.Release()
		t.Fatalf("reset all on a shared connection: %v", err)
	}
	read("a shared connection after reset all", conn.QueryRow)
	watch, err := pgx.ConnectConfig(ctx, conn.Conn().Config())
	conn.Release()
	if err != nil {
		t.Fatalf("connect from a pooled connection's configuration: %v", err)
	}
	t.Cleanup(func() { watch.Close(context.Background()) })
	read("a connection opened from a pooled connection's configuration", watch.QueryRow)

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
		read("the loop leases pool", leaseConn.QueryRow)
	}()
	outbox, err := store.Pool.Outbox()
	if err != nil {
		t.Fatalf("open the events outbox pool: %v", err)
	}
	read("the events outbox pool", outbox.QueryRow)
	trees, err := store.Pool.TextTrees()
	if err != nil {
		t.Fatalf("open the display tree fill pool: %v", err)
	}
	read("the display tree fill pool", trees.QueryRow)

	listener, err := store.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open a listener connection: %v", err)
	}
	t.Cleanup(func() { listener.Close(context.Background()) })
	read("a listener connection", listener.QueryRow)
	dedicated, err := store.Pool.Dedicated(ctx, "session settings test")
	if err != nil {
		t.Fatalf("open a dedicated connection: %v", err)
	}
	t.Cleanup(func() { dedicated.Close(context.Background()) })
	read("a dedicated connection", dedicated.QueryRow)

	copied, err := pgxpool.NewWithConfig(ctx, store.Pool.Config())
	if err != nil {
		t.Fatalf("open a pool from Pool.Config: %v", err)
	}
	t.Cleanup(copied.Close)
	read("a pool opened from Pool.Config, as the server process registry's is", copied.QueryRow)
}

// behindAView puts the version table behind a view of the same name whose filter calls guard, a
// boolean function the caller has created, so CheckVersions' read of the table answers only on a
// session guard passes: CheckVersions finds the table by information_schema.columns, which lists a
// view's columns too. The table and guard are put back when the test ends.
func behindAView(t *testing.T, store *Store, guard string) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`alter table ` + versionTable + ` rename to session_settings_test_versions`,
		`create view ` + versionTable + ` as select * from session_settings_test_versions where ` + guard + `()`,
	} {
		if _, err := store.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("put %s behind a view that %s guards: %v", versionTable, guard, err)
		}
	}
	t.Cleanup(func() {
		for _, statement := range []string{
			`drop view ` + versionTable,
			`alter table session_settings_test_versions rename to ` + versionTable,
			`drop function ` + guard + `()`,
		} {
			if _, err := store.Pool.Exec(context.Background(), statement); err != nil {
				t.Errorf("put %s back: %v", versionTable, err)
			}
		}
	})
}

// Every session Dispatch opens on its database runs with JIT off (sessionSettings says why): each
// session everySession walks, a connection Connect opens and the connections of CheckVersions. The
// database is given jit = on as its own default first, so a session that does not send the setting
// reads on whatever the server's default is, and the control, a plain connection to the same
// database, must read on: a row that reads off then reads what Dispatch sent.
func TestEverySessionDispatchOpensRunsWithJITOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, url := migratedToOne(t)
	if _, err := store.Pool.Exec(ctx, `do $$ begin execute format('alter database %I set jit = on', current_database()); end $$`); err != nil {
		t.Fatalf("make jit = on the database's own default: %v", err)
	}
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

	everySession(t, store, func(name string, query querier) {
		t.Helper()
		read(t, name, "off", query)
	})
	connected, err := Connect(ctx, url, "session settings test")
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { connected.Close(context.Background()) })
	read(t, "a connection Connect opens", "off", connected.QueryRow)

	// CheckVersions' own connection, read from the database's side with no hook in Dispatch: the
	// version table it reads is put behind a view whose filter refuses a session whose jit is not
	// off, which CheckVersions reads in its read-only transaction. The control: the plain
	// connection's read of the same view is refused.
	if _, err := store.Pool.Exec(ctx, `create function session_settings_test_jit_off() returns boolean language plpgsql volatile as $$
		begin
			if current_setting('jit') <> 'off' then
				raise exception 'this session runs with jit = %', current_setting('jit');
			end if;
			return true;
		end $$`); err != nil {
		t.Fatalf("create the view's guard: %v", err)
	}
	behindAView(t, store, "session_settings_test_jit_off")
	var versions int
	if err := plain.QueryRow(ctx, `select count(*) from `+versionTable).Scan(&versions); err == nil || !strings.Contains(err.Error(), "this session runs with jit = on") {
		t.Errorf("control: a plain connection's read of the view answered %d rows and error %v, want the view's refusal of jit = on: else the row below tests nothing", versions, err)
	}
	if _, err := CheckVersions(ctx, url); err != nil {
		t.Errorf("CheckVersions' own connection does not run with jit = off: %v", err)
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

// Every session Dispatch opens on its database carries the process identity its open is given
// (WithRuntimeParams): each session everySession walks, a connection Connect opens and the
// connection of CheckVersions read dispatch.instance and dispatch.capabilities as the option names
// them, a reset (discard all, reset all) included, since a startup value is the session's default.
// The control, a plain connection to the same database, reads neither, so a row that reads them
// reads what Dispatch sent. The option copies its map when called, so a caller that changes the map
// later changes no session. A URL that names a dispatch. setting itself, as a parameter or inside
// options, is refused before anything connects: its host is one nothing listens on, so a connect
// would fail with another error.
func TestEverySessionDispatchOpensCarriesTheProcessIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	want := map[string]string{"dispatch.instance": uuid.NewString(), "dispatch.capabilities": "fixture-a,restore-events"}
	given := maps.Clone(want)
	identity := WithRuntimeParams(given)
	clear(given)
	admin := adminDatabaseURL(t)
	url := testdb.DatabaseOn(t, admin.String(), "", "dispatch_test")
	store, err := Open(ctx, url, identity)
	if err != nil {
		t.Fatalf("open the database with an identity: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the identity database's pool to come back, so the pool closes", store.Pool.Close)
	})
	if err := store.migrate(ctx, thingsBase); err != nil {
		t.Fatalf("migrate to 0001: %v", err)
	}
	const readIdentity = `select current_setting('dispatch.instance', true), current_setting('dispatch.capabilities', true)`
	read := func(name string, query querier) {
		t.Helper()
		var instance, capabilities *string
		if err := query(ctx, readIdentity).Scan(&instance, &capabilities); err != nil {
			t.Fatalf("%s: read the identity: %v", name, err)
		}
		if instance == nil || *instance != want["dispatch.instance"] || capabilities == nil || *capabilities != want["dispatch.capabilities"] {
			t.Errorf("%s reads dispatch.instance %s and dispatch.capabilities %s, want %q and %q",
				name, nullable(instance), nullable(capabilities), want["dispatch.instance"], want["dispatch.capabilities"])
		}
	}

	plain, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("control: connect without Dispatch's settings: %v", err)
	}
	t.Cleanup(func() { plain.Close(context.Background()) })
	var instance, capabilities *string
	if err := plain.QueryRow(ctx, readIdentity).Scan(&instance, &capabilities); err != nil {
		t.Fatalf("control: read the identity on a plain connection: %v", err)
	}
	if instance != nil || capabilities != nil {
		t.Fatalf("control: a plain connection reads dispatch.instance %s and dispatch.capabilities %s, want neither: else the rows below test nothing",
			nullable(instance), nullable(capabilities))
	}

	everySession(t, store, read)
	connected, err := Connect(ctx, url, "session identity test", identity)
	if err != nil {
		t.Fatalf("Connect with the identity: %v", err)
	}
	t.Cleanup(func() { connected.Close(context.Background()) })
	read("a connection Connect opens", connected.QueryRow)

	if _, err := store.Pool.Exec(ctx, `create function session_settings_test_identity() returns boolean language plpgsql volatile as $$
		begin
			if current_setting('dispatch.instance', true) is distinct from '`+want["dispatch.instance"]+`' then
				raise exception 'this session carries dispatch.instance %', current_setting('dispatch.instance', true);
			end if;
			return true;
		end $$`); err != nil {
		t.Fatalf("create the view's guard: %v", err)
	}
	behindAView(t, store, "session_settings_test_identity")
	var versions int
	if err := plain.QueryRow(ctx, `select count(*) from `+versionTable).Scan(&versions); err == nil || !strings.Contains(err.Error(), "this session carries dispatch.instance") {
		t.Errorf("control: a plain connection's read of the view answered %d rows and error %v, want the view's refusal: else the row below tests nothing", versions, err)
	}
	if _, err := CheckVersions(ctx, url, identity); err != nil {
		t.Errorf("CheckVersions' own connection does not carry the identity: %v", err)
	}

	unreachable, err := neturl.Parse(url)
	if err != nil {
		t.Fatalf("parse the database's URL: %v", err)
	}
	unreachable.Host = "127.0.0.1:1"
	naming := func(name, value string) string {
		named := *unreachable
		query := named.Query()
		query.Set(name, value)
		// pgx reads a "+" in a query as itself, so a space goes as %20.
		named.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
		return named.String()
	}
	for _, refused := range []struct{ what, url, setting string }{
		{"a parameter", naming("dispatch.instance", "x"), "dispatch.instance"},
		{"a parameter in another case", naming("Dispatch.Capabilities", "x"), "Dispatch.Capabilities"},
		{"options' -c", naming("options", "-c dispatch.capabilities=y"), "dispatch.capabilities"},
		{"options' -c written as one word", naming("options", "-c statement_timeout=0 -cdispatch.instance=y"), "dispatch.instance"},
		{"options' --", naming("options", "--dispatch.instance=y"), "dispatch.instance"},
	} {
		opens := map[string]func() error{
			"Open": func() error {
				opened, err := Open(ctx, refused.url, identity)
				if err == nil {
					opened.Pool.Close()
				}
				return err
			},
			"ConnConfig":    func() error { _, err := ConnConfig(refused.url, identity); return err },
			"CheckVersions": func() error { _, err := CheckVersions(ctx, refused.url, identity); return err },
			"Connect": func() error {
				conn, err := Connect(ctx, refused.url, "session identity test", identity)
				if err == nil {
					conn.Close(ctx)
				}
				return err
			},
		}
		for opener, open := range opens {
			err := open()
			if err == nil || !strings.Contains(err.Error(), DSNSetting+" cannot be read") || !strings.Contains(err.Error(), refused.setting) {
				t.Errorf("%s of a URL that names %s in %s answered %v, want the refusal naming it", opener, refused.setting, refused.what, err)
			}
		}
	}
	if _, err := ConnConfig(naming("options", "-c application_name=dispatch.x"), identity); err != nil {
		t.Errorf("control: ConnConfig of a URL whose options name no dispatch. setting answered %v, want no refusal", err)
	}
}

// nullable prints a setting a read may answer null for.
func nullable(value *string) string {
	if value == nil {
		return "null"
	}
	return "\"" + *value + "\""
}
