package store

import (
	"context"
	neturl "net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestEverySessionDispatchOpensRunsWithJITOff(t *testing.T) {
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

func TestEverySessionDispatchOpensBoundsAnIdleTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, url := migratedToOne(t)
	store := openStoreAt(t, url)
	const setting = "idle_in_transaction_session_timeout"
	if _, err := store.Pool.Exec(ctx, `do $$ begin execute format('alter database %I set `+setting+` = ''1h''', current_database()); end $$`); err != nil {
		t.Fatalf("make 1h the database's own default: %v", err)
	}
	read := func(t *testing.T, name string, want time.Duration, query sessionQuery) {
		t.Helper()
		var bound int64
		if err := query(ctx, `select setting::bigint from pg_settings where name = '`+setting+`'`).Scan(&bound); err != nil {
			t.Fatalf("%s: read %s: %v", name, setting, err)
		}
		if got := time.Duration(bound) * time.Millisecond; got != want {
			t.Errorf("%s ends an idle transaction after %s, want %s", name, got, want)
		}
	}
	plain, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("control: connect without Dispatch's settings: %v", err)
	}
	t.Cleanup(func() { plain.Close(context.Background()) })
	read(t, "control: a plain connection to the database", time.Hour, plain.QueryRow)
	eachSessionDispatchOpens(t, ctx, store, func(name string, query sessionQuery) {
		t.Helper()
		read(t, name, IdleTransactionTimeout, query)
	})
	config, err := ConnConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	direct, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect with ConnConfig: %v", err)
	}
	t.Cleanup(func() { direct.Close(context.Background()) })
	read(t, "a connection of ConnConfig", IdleTransactionTimeout, direct.QueryRow)
	connected, err := Connect(ctx, url, "idle-bound")
	if err != nil {
		t.Fatalf("connect with Connect: %v", err)
	}
	t.Cleanup(func() { connected.Close(context.Background()) })
	read(t, "a connection of Connect", IdleTransactionTimeout, connected.QueryRow)
}

func TestEverySessionDispatchOpensRunsAtReadCommittedOnARepeatableReadDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first, url := migratedToOne(t)
	if _, err := first.Pool.Exec(ctx, `do $$ begin execute format('alter database %I set default_transaction_isolation = ''repeatable read''', current_database()); end $$`); err != nil {
		t.Fatalf("make repeatable read the database's own default: %v", err)
	}
	read := func(t *testing.T, name, want string, query sessionQuery) {
		t.Helper()
		var isolation string
		if err := query(ctx, "show transaction_isolation").Scan(&isolation); err != nil {
			t.Fatalf("%s: show transaction_isolation: %v", name, err)
		}
		if isolation != want {
			t.Errorf("%s runs at %q, want %s", name, isolation, want)
		}
	}

	plain, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("control: connect without Dispatch's settings: %v", err)
	}
	t.Cleanup(func() { plain.Close(context.Background()) })
	read(t, "control: a plain connection to the database", "repeatable read", plain.QueryRow)
	if t.Failed() {
		t.FailNow()
	}

	store, err := Open(ctx, url)
	if err != nil {
		t.Fatalf("open a store on the repeatable-read database: %v", err)
	}
	t.Cleanup(store.Pool.Close)
	eachSessionDispatchOpens(t, ctx, store, func(name string, query sessionQuery) {
		t.Helper()
		read(t, name, "read committed", query)
	})
	conn, err := ConnConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	single, err := pgx.ConnectConfig(ctx, conn)
	if err != nil {
		t.Fatalf("connect from ConnConfig: %v", err)
	}
	t.Cleanup(func() { single.Close(context.Background()) })
	read(t, "a connection from ConnConfig", "read committed", single.QueryRow)

	connected, err := Connect(ctx, url, "session settings test")
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { connected.Close(context.Background()) })
	read(t, "a connection from Connect", "read committed", connected.QueryRow)
	var name string
	if err := connected.QueryRow(ctx, "show application_name").Scan(&name); err != nil || name != "session settings test" {
		t.Errorf("a connection from Connect names itself %q (%v), want the name its caller gave", name, err)
	}

	asking, err := neturl.Parse(url)
	if err != nil {
		t.Fatalf("parse the database's URL: %v", err)
	}
	query := asking.Query()
	query.Set("default_transaction_isolation", "repeatable read")
	asking.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	asked, err := ConnConfig(asking.String())
	if err != nil {
		t.Fatalf("ConnConfig of a connection string asking repeatable read: %v", err)
	}
	if got := asked.RuntimeParams["default_transaction_isolation"]; got != "read committed" {
		t.Errorf("a connection string asking repeatable read leaves %q in the startup parameters, want read committed", got)
	}

	query = asking.Query()
	query.Del("default_transaction_isolation")
	query.Set("DEFAULT_TRANSACTION_ISOLATION", "repeatable read")
	query.Set("JIT", "on")
	asking.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	shouting, err := ConnConfig(asking.String())
	if err != nil {
		t.Fatalf("ConnConfig of a connection string naming the settings in upper case: %v", err)
	}
	for _, name := range []string{"DEFAULT_TRANSACTION_ISOLATION", "JIT"} {
		if got, ok := shouting.RuntimeParams[name]; ok {
			t.Errorf("a connection string naming %s in upper case leaves %q under that name in the startup parameters, beside the setting's own", name, got)
		}
	}
	shout, err := pgx.ConnectConfig(ctx, shouting)
	if err != nil {
		t.Fatalf("connect from a connection string naming the settings in upper case: %v", err)
	}
	t.Cleanup(func() { shout.Close(context.Background()) })
	read(t, "a connection whose connection string named the isolation in upper case", "read committed", shout.QueryRow)
}

type sessionQuery func(ctx context.Context, sql string, args ...any) pgx.Row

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
	separate("GitHub targeted GraphQL", func() (*pgxpool.Pool, error) { return s.Pool.githubGraphQLPool(false) })
	separate("GitHub bulk GraphQL", func() (*pgxpool.Pool, error) { return s.Pool.githubGraphQLPool(true) })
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
	if err := s.Pool.OpenRelay(); err != nil {
		t.Fatalf("open the delivery relay pool: %v", err)
	}
	read("the delivery relay pool", s.Pool.relay.Load().QueryRow)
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
