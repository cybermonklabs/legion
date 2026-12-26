package store

import (
	"context"
	neturl "net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// Every session Dispatch opens on its database runs with JIT off (sessionSettings says why): the
// shared pool, before and after the reset the migration runner gives a connection; each purpose
// pool PurposePool.Open opens and the connections Hijack and Dedicated hand out; a pool or a
// connection opened from Pool.Config or from a pooled connection's own configuration, as the server
// process registry's pool, the migration runner's lock watch and the tests' own pools are; and the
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

const testTextTreeStatementTimeout = time.Minute

func eachSessionDispatchOpens(t *testing.T, ctx context.Context, s *Store, read func(name string, query sessionQuery)) {
	t.Helper()
	purpose := func(spec Purpose) *PurposePool {
		t.Helper()
		pool := NewPurposePool(s.Pool, spec)
		t.Cleanup(pool.Close)
		return pool
	}
	separate := func(spec Purpose) {
		t.Helper()
		pool, err := purpose(spec).Open()
		if err != nil {
			t.Fatalf("open the %s pool: %v", spec.Name, err)
		}
		read("the "+spec.Name+" pool", pool.QueryRow)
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

	for _, spec := range []Purpose{
		testRoomsPurpose, testRoomAppendsPurpose, testCompactionPurpose, testHorizonPurpose, testHealthPurpose, testRelayPurpose,
	} {
		separate(spec)
	}
	func() {
		callers, err := NewLeaseCallers(purpose(testLeasePurpose), int(testLeasePurpose.Size))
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
	trees := testTextTreesPurpose
	trees.Settings = map[string]string{"statement_timeout": strconv.FormatInt(StatementTimeout(testTextTreeStatementTimeout).Milliseconds(), 10)}
	for _, spec := range []Purpose{testOutboxPurpose, trees} {
		opened, err := purpose(spec).Open()
		if err != nil {
			t.Fatalf("open the %s pool: %v", spec.Name, err)
		}
		read("the "+spec.Name+" pool under the shared pool's decorators", NewPool(opened, WithSameDecorators(s.Pool)).QueryRow)
	}

	listen := purpose(testListenerPurpose)
	listener, err := Hijack(ctx, s.Pool, listen)
	if err != nil {
		t.Fatalf("open a listener connection: %v", err)
	}
	t.Cleanup(func() { listener.Close(context.Background()) })
	read("a listener connection", listener.QueryRow)
	dedicated, err := Dedicated(ctx, s.Pool, listen, "session settings test")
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
}
