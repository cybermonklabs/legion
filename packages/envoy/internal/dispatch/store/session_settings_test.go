package store

import (
	"context"
	neturl "net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Every session Dispatch opens on its database runs with JIT off (sessionSettings says why): each
// session eachSessionDispatchOpens walks, and the connections of Census and CheckVersions. The
// database is given jit = on as its own default first, so a session that does not send the setting
// reads on whatever the server's default is, and the control, a plain connection to the same
// database, must read on: a row that reads off then reads what Dispatch sent.
func TestEveryPoolAndConnectionSetsSessionSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, url := migratedToOne(t)
	if _, err := store.Pool.Exec(ctx, `do $$ begin execute format('alter database %I set jit = on', current_database()); end $$`); err != nil {
		t.Fatalf("make jit = on the database's own default: %v", err)
	}
	read := func(t *testing.T, name, want string, query sessionQuery) {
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

	eachSessionDispatchOpens(t, ctx, store, func(name string, query sessionQuery) {
		t.Helper()
		read(t, name, "off", query)
	})

	// CheckVersions' own connection, read from the database's side with no hook in Dispatch: the
	// version table it reads is put behind a view, under the same name, whose filter refuses a
	// session whose jit is not off. CheckVersions finds the table by information_schema.columns,
	// which lists a view's columns too, and reads it in its read-only transaction, so the read
	// answers only on a session that runs with jit = off. The control: the plain connection's read
	// of the same view is refused. The table is put back before the census below reads it.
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

	// The census reads its own session's setting: a census counting the settings that are not off
	// refuses its migration unless the census's connection runs with jit = off.
	report, err := census(ctx, url, withCheck("select count(*) from pg_settings where name = 'jit' and setting <> 'off'"), pgmigrate.CensusOptions{})
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	if got := refusals(report); len(got) != 0 {
		t.Errorf("the census's own connection does not run with jit = off: refusals %v", got)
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

// sessionQuery sends one statement on a session and answers its row.
type sessionQuery func(ctx context.Context, sql string, args ...any) pgx.Row

// eachSessionDispatchOpens calls read, by name, with each kind of session s opens on its database:
// the shared pool, before and after the reset the migration runner gives a connection
// (pgmigrate.ResetSession); a connection opened from a pooled connection's own configuration, as
// the migration runner's lock watch is; each pool Pool.separate opens, and the events outbox's and
// the display tree fill's; the connections Listener and Dedicated hand out; and pools opened
// from Pool.Config and Pool.RegistryConfig. Each connection and pool it opens itself closes
// when t ends. TestEveryPoolAndConnectionSetsSessionSettings and
// TestTheServersRoleStartsEverySessionAtAThirtySecondStatementTimeout read this one list, so a
// pool added to it is held to both settings.
func eachSessionDispatchOpens(t *testing.T, ctx context.Context, s *Store, read func(name string, query sessionQuery)) {
	t.Helper()
	separate := func(name string, open func() (*pgxpool.Pool, error)) {
		t.Helper()
		pool, err := open()
		if err != nil {
			t.Fatalf("open the %s pool: %v", name, err)
		}
		read("the "+name+" pool", pool.QueryRow)
	}

	read("the shared pool", s.Pool.QueryRow)
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a shared connection: %v", err)
	}
	if err := pgmigrate.ResetSession(ctx, conn.Conn()); err != nil {
		conn.Release()
		t.Fatalf("reset the session as the migration runner does: %v", err)
	}
	read("a shared connection after discard all", conn.QueryRow)
	watch, err := pgx.ConnectConfig(ctx, conn.Conn().Config())
	conn.Release()
	if err != nil {
		t.Fatalf("connect from a pooled connection's configuration: %v", err)
	}
	t.Cleanup(func() { watch.Close(context.Background()) })
	read("a connection opened from a pooled connection's configuration", watch.QueryRow)

	separate("document rooms", s.Pool.Rooms)
	separate("document room appends", s.Pool.RoomAppends)
	separate("document compaction", s.Pool.Compaction)
	separate("event horizon", s.Pool.Horizon)
	separate("health", s.Pool.healthPool)
	separate("loop leases", func() (*pgxpool.Pool, error) {
		leases, err := s.Pool.Leases()
		if err != nil {
			return nil, err
		}
		reservation, err := leases.For("session settings test")
		if err != nil {
			return nil, err
		}
		return reservation.Pool()
	})
	outbox, err := s.Pool.Outbox()
	if err != nil {
		t.Fatalf("open the events outbox pool: %v", err)
	}
	read("the events outbox pool", outbox.QueryRow)
	trees, err := s.Pool.TextTrees()
	if err != nil {
		t.Fatalf("open the display tree fill pool: %v", err)
	}
	read("the display tree fill pool", trees.QueryRow)

	listener, err := s.Pool.Listener(ctx)
	if err != nil {
		t.Fatalf("open a listener connection: %v", err)
	}
	t.Cleanup(func() { listener.Close(context.Background()) })
	read("a listener connection", listener.QueryRow)
	dedicated, err := s.Pool.Dedicated(ctx, "session settings test")
	if err != nil {
		t.Fatalf("open a dedicated connection: %v", err)
	}
	t.Cleanup(func() { dedicated.Close(context.Background()) })
	read("a dedicated connection", dedicated.QueryRow)

	copied, err := pgxpool.NewWithConfig(ctx, s.Pool.Config())
	if err != nil {
		t.Fatalf("open a pool from Pool.Config: %v", err)
	}
	t.Cleanup(copied.Close)
	read("a pool opened from Pool.Config", copied.QueryRow)

	registryConfig, err := s.Pool.RegistryConfig()
	if err != nil {
		t.Fatalf("get the registry pool configuration: %v", err)
	}
	registry, err := pgxpool.NewWithConfig(ctx, registryConfig)
	if err != nil {
		t.Fatalf("open the registry pool: %v", err)
	}
	t.Cleanup(registry.Close)
	read("the registry pool", registry.QueryRow)
}
