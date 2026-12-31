package store

import (
	"bytes"
	"context"
	neturl "net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEverySessionDispatchOpensRunsWithJITOff(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	fixture, url := migratedToOne(t)
	for _, setting := range []string{
		"jit = on",
		"datestyle = 'German, DMY'",
		"intervalstyle = sql_standard",
		"bytea_output = escape",
		"extra_float_digits = -12",
		"timezone = 'Pacific/Auckland'",
		"application_name = 'dispatch-text-database'",
		"lock_timeout = '123ms'",
	} {
		if _, err := fixture.Pool.Exec(ctx, "alter database "+pgx.Identifier{fixture.Pool.Config().ConnConfig.Database}.Sanitize()+" set "+setting); err != nil {
			t.Fatalf("set the isolated database's default %s: %v", setting, err)
		}
	}
	isolatedURL := IsolatedSessionURLForTest(t, url)
	store := storeWithPool(t, isolatedURL, func(config *pgxpool.Config) {
		RemoveEmptySessionParamsForTest(config.ConnConfig)
	})
	inherited := sessionTextContext{
		zone: "Pacific/Auckland", application: "dispatch-text-database", lockTimeout: "123ms",
		local: time.Date(2026, 11, 11, 12, 45, 12, 345678000, time.UTC),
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

	plainConfig, err := pgx.ParseConfig(isolatedURL)
	if err != nil {
		t.Fatalf("control: parse the isolated configuration: %v", err)
	}
	RemoveEmptySessionParamsForTest(plainConfig)
	plain, err := pgx.ConnectConfig(ctx, plainConfig)
	if err != nil {
		t.Fatalf("control: connect without Dispatch's settings: %v", err)
	}
	t.Cleanup(func() { plain.Close(context.Background()) })
	read(t, "control: a plain connection to the database", "on", plain.QueryRow)
	readSessionOutputSettings(t, ctx, plain.QueryRow, [4]string{"German, DMY", "sql_standard", "escape", "-12"})
	readSessionTextValues(t, ctx, "plain cached binary control", plain.QueryRow, inherited, pgx.QueryExecModeCacheStatement)
	if t.Failed() {
		t.FailNow()
	}

	eachSessionDispatchOpens(t, ctx, store, func(name string, query sessionQuery) {
		t.Helper()
		read(t, name, "off", query)
		want := inherited
		want.application = ""
		want.dateStyle = "ISO"
		readSessionTextValues(t, ctx, name, query, want, pgx.QueryExecModeExec)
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

	for _, tc := range []struct {
		name       string
		keys       []string
		duplicates bool
		options    string
	}{
		{name: "lowercase", keys: []string{"jit", "datestyle", "intervalstyle", "bytea_output", "extra_float_digits"}},
		{name: "mixed case", keys: []string{"JiT", "DateStyle", "IntervalStyle", "BYTEA_OUTPUT", "Extra_Float_Digits"}},
		{name: "duplicate case", keys: []string{"jit", "datestyle", "intervalstyle", "bytea_output", "extra_float_digits"}, duplicates: true},
		{name: "options short", options: "-c jit=on -c DateStyle=SQL,DMY -c IntervalStyle=iso_8601 -c bytea_output=escape -c extra_float_digits=-15 -c TimeZone=Asia/Kathmandu -c application_name=dispatch-text-dsn -c lock_timeout=321ms"},
		{name: "options long", options: "--jit=on --DateStyle=SQL,DMY --IntervalStyle=iso_8601 --bytea_output=escape --extra_float_digits=-15 --TimeZone=Asia/Kathmandu --application_name=dispatch-text-dsn --lock_timeout=321ms"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asking, err := neturl.Parse(isolatedURL)
			if err != nil {
				t.Fatal("parse the isolated database's URL")
			}
			params := neturl.Values{}
			if tc.options != "" {
				params.Set("options", tc.options)
			} else {
				values := []string{"on", "SQL,DMY", "iso_8601", "escape", "-15"}
				for i, name := range tc.keys {
					params.Set(name, values[i])
					if tc.duplicates {
						params.Set(strings.ToUpper(name), values[i])
					}
				}
				params.Set("TimeZone", "Asia/Kathmandu")
				params.Set("application_name", "dispatch-text-dsn")
				params.Set("lock_timeout", "321ms")
			}
			asking.RawQuery = strings.Trim(asking.RawQuery+"&"+strings.ReplaceAll(params.Encode(), "+", "%20"), "&")
			want := sessionTextContext{
				zone: "Asia/Kathmandu", application: "dispatch-text-dsn", lockTimeout: "321ms",
				local: time.Date(2026, 11, 11, 5, 30, 12, 345678000, time.UTC),
			}
			controlConfig, err := pgx.ParseConfig(asking.String())
			if err != nil {
				t.Fatalf("parse the unnormalized control: %v", err)
			}
			RemoveEmptySessionParamsForTest(controlConfig)
			control, err := pgx.ConnectConfig(ctx, controlConfig)
			if err != nil {
				t.Fatalf("connect the unnormalized control: %v", err)
			}
			defer func() {
				if err := control.Close(ctx); err != nil {
					t.Errorf("close the unnormalized control: %v", err)
				}
			}()
			read(t, "unnormalized DSN control", "on", control.QueryRow)
			readSessionOutputSettings(t, ctx, control.QueryRow, [4]string{"SQL, DMY", "iso_8601", "escape", "-15"})
			readSessionTextValues(t, ctx, "unnormalized DSN cached binary control", control.QueryRow, want, pgx.QueryExecModeCacheStatement)
			want.dateStyle = "ISO"
			if tc.options != "" {
				want.dateStyle = "ISO, DMY"
			}

			direct, err := ConnConfig(asking.String())
			if err != nil {
				t.Fatalf("construct the direct configuration: %v", err)
			}
			RemoveEmptySessionParamsForTest(direct)
			readCanonicalSessionKeys(t, direct)
			conn, err := pgx.ConnectConfig(ctx, direct)
			if err != nil {
				t.Fatalf("connect with the direct configuration: %v", err)
			}
			defer func() {
				if err := conn.Close(ctx); err != nil {
					t.Errorf("close the direct connection: %v", err)
				}
			}()
			read(t, "direct connection", "off", conn.QueryRow)
			readSessionTextValues(t, ctx, "direct connection", conn.QueryRow, want, pgx.QueryExecModeExec)
			if err := pgmigrate.ResetSession(ctx, conn); err != nil {
				t.Fatalf("reset the direct connection: %v", err)
			}
			readSessionTextValues(t, ctx, "direct connection after discard all", conn.QueryRow, want, pgx.QueryExecModeExec)

			pooled, err := PoolConfig(asking.String())
			if err != nil {
				t.Fatalf("construct the pooled configuration: %v", err)
			}
			RemoveEmptySessionParamsForTest(pooled.ConnConfig)
			readCanonicalSessionKeys(t, pooled.ConnConfig)
			pooled.MaxConns, pooled.MinConns, pooled.MinIdleConns = 1, 0, 0
			pool, err := pgxpool.NewWithConfig(ctx, pooled)
			if err != nil {
				t.Fatalf("open the configured pool: %v", err)
			}
			defer pool.Close()
			held, err := pool.Acquire(ctx)
			if err != nil {
				t.Fatalf("acquire the configured connection: %v", err)
			}
			defer held.Release()
			read(t, "pooled connection", "off", held.QueryRow)
			readSessionTextValues(t, ctx, "pooled connection", held.QueryRow, want, pgx.QueryExecModeExec)
			if err := pgmigrate.ResetSession(ctx, held.Conn()); err != nil {
				t.Fatalf("reset the pooled connection: %v", err)
			}
			readSessionTextValues(t, ctx, "pooled connection after discard all", held.QueryRow, want, pgx.QueryExecModeExec)
		})
	}
}

// IsolatedSessionURLForTest suppresses inherited startup settings without changing transport or authentication options.
func IsolatedSessionURLForTest(t *testing.T, databaseURL string) string {
	t.Helper()
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse the database configuration: %v", err)
	}
	parsed, err := neturl.Parse(databaseURL)
	if err != nil {
		t.Fatal("parse the isolated database URL")
	}
	cleared := neturl.Values{}
	for name := range config.RuntimeParams {
		if !strings.HasPrefix(name, "pool_") {
			cleared.Set(name, "")
		}
	}
	parsed.RawQuery = strings.Trim(parsed.RawQuery+"&"+strings.ReplaceAll(cleared.Encode(), "+", "%20"), "&")
	return parsed.String()
}

// RemoveEmptySessionParamsForTest removes suppressed settings after production configuration applies its defaults.
func RemoveEmptySessionParamsForTest(config *pgx.ConnConfig) {
	for name, value := range config.RuntimeParams {
		if value == "" {
			delete(config.RuntimeParams, name)
		}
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

type sessionTextContext struct {
	zone, application, lockTimeout, dateStyle string
	local                                     time.Time
}

func readSessionOutputSettings(t *testing.T, ctx context.Context, query sessionQuery, want [4]string) {
	t.Helper()
	var got [4]string
	if err := query(ctx, `select current_setting('datestyle'), current_setting('intervalstyle'),
		current_setting('bytea_output'), current_setting('extra_float_digits')`).Scan(&got[0], &got[1], &got[2], &got[3]); err != nil {
		t.Fatalf("read the unnormalized control's output settings: %v", err)
	}
	if got != want {
		t.Fatalf("unnormalized control output settings = %q, want %q", got, want)
	}
}

func readCanonicalSessionKeys(t *testing.T, config *pgx.ConnConfig) {
	t.Helper()
	for _, name := range []string{"jit", "datestyle", "intervalstyle", "bytea_output", "extra_float_digits"} {
		count := 0
		for key := range config.RuntimeParams {
			if strings.EqualFold(key, name) {
				count++
				if key != name {
					t.Errorf("configuration sends noncanonical startup key %q", key)
				}
			}
		}
		if count != 1 {
			t.Errorf("configuration sends %d case-insensitive copies of %s, want one", count, name)
		}
	}
}

func readSessionTextValues(t *testing.T, ctx context.Context, name string, query sessionQuery, want sessionTextContext, args ...any) {
	t.Helper()
	var stamp, local time.Time
	var date, ambiguous pgtype.Date
	var interval pgtype.Interval
	var data []byte
	var float4 float32
	var float8 float64
	var zone, application, lockTimeout, dateStyle string
	if err := query(ctx, `select timestamptz '2026-11-10 23:45:12.345678+00', make_date(2026, 11, 10),
		make_interval(years => 1, months => 2, days => -3, hours => -4, mins => -5, secs => -6.000007),
		decode('00275c80ff', 'hex'), 1.2345678::float4, 1.2345678901234567::float8,
		timestamptz '2026-11-10 23:45:12.345678+00'::timestamp,
		current_setting('TimeZone'), current_setting('application_name'), current_setting('lock_timeout'),
		current_setting('datestyle'), date '10/11/2026'`, args...).Scan(
		&stamp, &date, &interval, &data, &float4, &float8, &local, &zone, &application, &lockTimeout, &dateStyle, &ambiguous,
	); err != nil {
		t.Fatalf("%s: decode scalar results: %v", name, err)
	}
	if want := time.Date(2026, 11, 10, 23, 45, 12, 345678000, time.UTC); !stamp.Equal(want) {
		t.Errorf("%s: timestamptz = %s, want %s", name, stamp, want)
	}
	if want := (pgtype.Date{Time: time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC), Valid: true}); date != want {
		t.Errorf("%s: date = %+v, want %+v", name, date, want)
	}
	if want := (pgtype.Interval{Months: 14, Days: -3, Microseconds: -14706000007, Valid: true}); interval != want {
		t.Errorf("%s: interval = %+v, want %+v", name, interval, want)
	}
	if !bytes.Equal(data, []byte{0, 39, 92, 128, 255}) || float4 != float32(1.2345678) || float8 != 1.2345678901234567 {
		t.Errorf("%s: bytea = %x, float4 = %.9g, float8 = %.17g, want 00275c80ff, 1.2345678, 1.2345678901234567", name, data, float4, float8)
	}
	if !local.Equal(want.local) || zone != want.zone || (want.application != "" && application != want.application) || lockTimeout != want.lockTimeout {
		t.Errorf("%s: local timestamp = %s, zone = %q, application = %q, lock timeout = %q, want %+v", name, local, zone, application, lockTimeout, want)
	}
	if want.dateStyle != "" && strings.Split(dateStyle, ",")[0] != "ISO" {
		t.Errorf("%s: output DateStyle = %q, want ISO style", name, dateStyle)
	}
	if want.dateStyle == "ISO, DMY" && (dateStyle != want.dateStyle || ambiguous != date) {
		t.Errorf("%s: DateOrder changed: DateStyle = %q, ambiguous date = %+v, want ISO, DMY and %+v", name, dateStyle, ambiguous, date)
	}
}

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

	separate("document rooms", func() (*pgxpool.Pool, error) { return separateTestPgx(s.Pool.Rooms) })
	separate("document checks", func() (*pgxpool.Pool, error) { return separateTestPgx(s.Pool.DocumentChecks) })
	separate("document room appends", s.Pool.RoomAppends)
	separate("document compaction", func() (*pgxpool.Pool, error) { return separateTestPgx(s.Pool.Compaction) })
	separate("background index builds", s.Pool.IndexBuilds)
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
