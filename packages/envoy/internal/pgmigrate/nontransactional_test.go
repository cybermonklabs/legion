package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func TestLoadNonTransactionalMigration(t *testing.T) {
	t.Parallel()
	for name, sql := range map[string]string{
		"one index":         "create index concurrently if not exists things_kind on things (kind);",
		"literal semicolon": "create index concurrently if not exists things_kind on things ((kind || ';')); -- ;\n",
		"one dropped index": "drop index concurrently if exists things_kind;",
		"a dropped index qualified by its schema, restrict written out": "drop index concurrently if exists public.things_kind restrict;",
	} {
		t.Run(name, func(t *testing.T) {
			migrations, err := Load(fstest.MapFS{"migrations/0001_index.up.sql": {Data: []byte("-- pgmigrate:non-transactional\n" + sql)}}, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			if !migrations[0].NonTransactional {
				t.Fatal("header did not select execution outside a transaction")
			}
		})
	}
}

// The marker's words inside a literal, or in prose of a longer comment, are text: the file is an
// ordinary migration. The marker as a comment of its own on any line but the first is refused
// (TestLoadRefusesTheNonTransactionalMarkerBelowTheFirstLine).
func TestLoadDoesNotReadAMarkerInsideSQLAsAnExecutionMode(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"-- see `-- pgmigrate:non-transactional` in the README\nselect 1; select 2;",
		"select $$\n-- pgmigrate:non-transactional\n$$;",
	} {
		migrations, err := Load(fstest.MapFS{"migrations/0001_normal.up.sql": {Data: []byte(sql)}}, "migrations")
		if err != nil || migrations[0].NonTransactional {
			t.Fatalf("ordinary migration = %+v, %v", migrations, err)
		}
	}
}

// A replaces line, or any other line, written above the non-transactional marker leaves the marker
// where nonTransactionalHeader does not read it, so the file would run in a transaction; the
// loader refuses it, naming the file and the marker's line. Before this rule the first case loaded
// as a transactional migration, and an earlier version of the test above accepted the second. The
// control is the same file with the marker first and the replaces line after it, which loads as
// non-transactional and declares the line.
func TestLoadRefusesTheNonTransactionalMarkerBelowTheFirstLine(t *testing.T) {
	t.Parallel()
	index := "create index concurrently if not exists things_kind on things (kind);\n"
	replaces := "-- replaces: 0001_index.up.sql sha256:" + strings.Repeat("0", 64) + "\n"
	for name, sql := range map[string]string{
		"below a replaces line":       replaces + "-- pgmigrate:non-transactional\n" + index,
		"below an ordinary comment":   "-- ordinary header\n-- pgmigrate:non-transactional\nselect 1; select 2;",
		"indented, with CRLF endings": "-- header\r\n  -- pgmigrate:non-transactional\r\n" + index,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Load(fstest.MapFS{"migrations/0001_index.up.sql": {Data: []byte(sql)}}, "migrations")
			if err == nil || len(got) != 0 || !strings.Contains(err.Error(), "migration 0001_index.up.sql line 2: the -- pgmigrate:non-transactional marker is read on the first line alone") {
				t.Fatalf("Load = %+v, %v; want a refusal naming the file and line 2", got, err)
			}
		})
	}
	t.Run("control: the marker first, the replaces line after it", func(t *testing.T) {
		got, err := Load(fstest.MapFS{"migrations/0001_index.up.sql": {Data: []byte("-- pgmigrate:non-transactional\n" + replaces + index)}}, "migrations")
		if err != nil {
			t.Fatalf("Load: %v", err)
		}
		if !got[0].NonTransactional || len(got[0].Replaces) != 1 {
			t.Errorf("non-transactional %v, replaces %v; want the marker read and the line declared", got[0].NonTransactional, got[0].Replaces)
		}
	})
}

// Load refuses, naming the file, every marked statement but the two shapes, a concurrent build,
// unique or not, and a concurrent drop of one index: each drop row below is a shape that can
// hold off the table's reads (a plain drop), fails a retry (no IF EXISTS), drops what the
// statement does not name (CASCADE), drops more than one object, drops no index, or stands beside
// a second statement.
func TestLoadRefusesUnsafeNonTransactionalMigrations(t *testing.T) {
	t.Parallel()
	for name, sql := range map[string]string{
		"two statements":           "create index concurrently if not exists i on things (kind); select 1;",
		"not idempotent":           "create index concurrently i on things (kind);",
		"not concurrent":           "create index if not exists i on things (kind);",
		"unique, not concurrent":   "create unique index if not exists i on things (kind);",
		"transaction control":      "begin;",
		"no statement":             "-- nothing\n",
		"invalid SQL":              "create index concurrently if not exists",
		"a plain drop":             "drop index if exists things_kind;",
		"a drop without if exists": "drop index concurrently things_kind;",
		"a drop with cascade":      "drop index concurrently if exists things_kind cascade;",
		"a drop of two indexes":    "drop index concurrently if exists things_kind, things_other;",
		"a drop of a table":        "drop table if exists things;",
		"a drop and a build":       "drop index concurrently if exists things_kind; create index concurrently if not exists i on things (kind);",
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Load(fstest.MapFS{"migrations/0001_index.up.sql": {Data: []byte("-- pgmigrate:non-transactional\n" + sql)}}, "migrations")
			if err == nil || len(got) != 0 || !strings.Contains(err.Error(), "0001_index.up.sql") {
				t.Fatalf("Load = %v, %v; want whole-set refusal naming the file", got, err)
			}
		})
	}
}

// Load admits a marked unique concurrent build beside the transactional migrations before it, as
// it admits a plain one. The loader that refused it is this test's control.
func TestLoadAdmitsAUniqueConcurrentBuild(t *testing.T) {
	t.Parallel()
	set := fstest.MapFS{
		"migrations/0001_first.up.sql":  {Data: []byte("select 1")},
		"migrations/0002_unique.up.sql": {Data: []byte("-- pgmigrate:non-transactional\n" + uniqueIndexMigration().SQL)},
	}
	migrations, err := Load(set, "migrations")
	if err != nil || len(migrations) != 2 || migrations[1].Name != "0002_unique.up.sql" || !migrations[1].NonTransactional {
		t.Fatalf("Load = %+v, %v; want both migrations, the unique concurrent build marked non-transactional", migrations, err)
	}
}

// LoadBuilt keeps every check of Load's that reads no statement: a marker below the first line is
// refused there too, and a marker on the first line selects execution outside a transaction.
func TestLoadBuiltKeepsTheMarkerChecks(t *testing.T) {
	t.Parallel()
	index := "create index concurrently if not exists things_kind on things (kind);\n"
	got, err := LoadBuilt(fstest.MapFS{"migrations/0001_index.up.sql": {Data: []byte("-- ordinary header\n-- pgmigrate:non-transactional\n" + index)}}, "migrations")
	if err == nil || len(got) != 0 || !strings.Contains(err.Error(), "migration 0001_index.up.sql line 2") {
		t.Fatalf("LoadBuilt = %+v, %v; want the refusal Load gives a marker on line 2", got, err)
	}
	got, err = LoadBuilt(fstest.MapFS{"migrations/0001_index.up.sql": {Data: []byte("-- pgmigrate:non-transactional\n" + index)}}, "migrations")
	if err != nil || len(got) != 1 || !got[0].NonTransactional {
		t.Fatalf("LoadBuilt = %+v, %v; want one migration marked non-transactional", got, err)
	}
}

// A runner that reads its set with LoadBuilt reaches a marked migration's statement unchecked, so
// ExecNonTransactional is what refuses the statements Load refuses
// (TestLoadRefusesUnsafeNonTransactionalMigrations), before anything of them runs: each case's
// statement would build its relation, open a transaction, or drop an index the row made, on the
// table it names, and after the refusal the relation it would build is not there, the index it
// would drop still is, and the session is idle. The controls are a build and a drop Load admits,
// which the same call runs, so the check that a relation is absent can see one that is there, and
// the check that an index stands can see one dropped.
func TestExecNonTransactionalRefusesWhatLoadRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, sql string
		// relations are the relations the statement would make if it ran, and dropped the
		// indexes it would drop, which the row makes first.
		relations, dropped []string
	}{
		{"two statements", "create index concurrently if not exists things_kind on things (kind); create table leaked (id integer);", []string{"things_kind", "leaked"}, nil},
		{"not idempotent", "create index concurrently things_kind on things (kind);", []string{"things_kind"}, nil},
		{"not concurrent", "create index if not exists things_kind on things (kind);", []string{"things_kind"}, nil},
		{"unique, not concurrent", "create unique index if not exists things_kind on things (kind);", []string{"things_kind"}, nil},
		{"not an index", "create table leaked (id integer);", []string{"leaked"}, nil},
		{"transaction control", "begin;", nil, nil},
		{"no statement", "-- nothing\n", nil, nil},
		{"invalid SQL", "create index concurrently if not exists", nil, nil},
		{"a plain drop", "drop index things_kind;", nil, []string{"things_kind"}},
		{"a drop with cascade", "drop index concurrently if exists things_kind cascade;", nil, []string{"things_kind"}},
		{"a drop of two indexes", "drop index concurrently if exists things_kind, things_other;", nil, []string{"things_kind", "things_other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			conn := connect(t, ctx, testpg.URL(t))
			if _, err := conn.Exec(ctx, "create table things (kind text)"); err != nil {
				t.Fatal(err)
			}
			for _, name := range tc.dropped {
				if _, err := conn.Exec(ctx, "create index "+name+" on things (kind)"); err != nil {
					t.Fatal(err)
				}
			}
			migration := Migration{Name: "0001_index.up.sql", SQL: tc.sql, NonTransactional: true}
			err := ExecNonTransactional(ctx, conn, migration, nil)
			if err == nil || !strings.Contains(err.Error(), "migration 0001_index.up.sql: ") || !strings.Contains(err.Error(), "non-transactional migration") {
				t.Fatalf("ExecNonTransactional(%q) = %v, want a refusal naming the migration", tc.sql, err)
			}
			for _, name := range tc.relations {
				if got := indexState(t, ctx, conn, name); got != (relation{}) {
					t.Errorf("after the refusal %s is %+v, want no relation of that name: the statement ran", name, got)
				}
			}
			for _, name := range tc.dropped {
				if got := indexState(t, ctx, conn, name); got != (relation{OID: got.OID, Index: true, Valid: true, Table: "things"}) || got.OID == 0 {
					t.Errorf("after the refusal %s is %+v, want the valid index on things the row made: the statement ran", name, got)
				}
			}
			if status := conn.PgConn().TxStatus(); status != 'I' {
				t.Errorf("after the refusal the session's transaction status is %q, want idle", status)
			}
		})
	}
	t.Run("control: the build Load admits is built", func(t *testing.T) {
		ctx := context.Background()
		conn := connect(t, ctx, testpg.URL(t))
		if _, err := conn.Exec(ctx, "create table things (kind text)"); err != nil {
			t.Fatal(err)
		}
		if err := ExecNonTransactional(ctx, conn, indexMigration(), nil); err != nil {
			t.Fatalf("ExecNonTransactional = %v, want the index built", err)
		}
		if got := indexState(t, ctx, conn, "things_kind"); !got.Index || !got.Valid {
			t.Fatalf("things_kind = %+v, want a valid index", got)
		}
	})
	t.Run("control: the drop Load admits drops", func(t *testing.T) {
		ctx := context.Background()
		conn := connect(t, ctx, testpg.URL(t))
		if _, err := conn.Exec(ctx, "create table things (kind text); create index things_kind on things (kind)"); err != nil {
			t.Fatal(err)
		}
		if err := ExecNonTransactional(ctx, conn, dropMigration(), nil); err != nil {
			t.Fatalf("ExecNonTransactional = %v, want the index dropped", err)
		}
		if got := indexState(t, ctx, conn, "things_kind"); got != (relation{}) {
			t.Fatalf("things_kind = %+v, want no relation of that name", got)
		}
	})
}

// A concurrent build runs with no statement bound (indexBuildSettings), so a build migration that
// declares one (-- pgmigrate:statement-timeout) would read as bounded and run unbounded: Load
// refuses the set, naming the file and the reason, and ExecNonTransactional refuses the migration
// that LoadBuilt reads unchecked before anything of it runs, so nothing is built and the session
// stays idle. The controls are the same build declaring nothing, which Load admits and
// ExecNonTransactional builds; a drop that declares a bound loads with it
// (TestAStatementTimeoutDeclarationIsReadAndAMalformedOneIsRefused).
func TestABuildThatDeclaresAStatementBoundIsRefused(t *testing.T) {
	t.Parallel()
	const build = "create index concurrently if not exists things_kind on things (kind)"
	const want = "migration 0001_index.up.sql: non-transactional migration declares a statement timeout of 20m0s on a concurrent index build"
	declared := fstest.MapFS{"migrations/0001_index.up.sql": file(nonTransactionalMarker + "\n-- pgmigrate:statement-timeout 20m\n" + build)}
	if migrations, err := Load(declared, "migrations"); err == nil || migrations != nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Load = %+v, %v; want no migration and a refusal containing %q", migrations, err, want)
	}
	if migrations, err := Load(fstest.MapFS{"migrations/0001_index.up.sql": file(nonTransactionalMarker + "\n" + build)}, "migrations"); err != nil || len(migrations) != 1 {
		t.Fatalf("control: Load of the build declaring nothing = %+v, %v; want its one migration", migrations, err)
	}
	built, err := LoadBuilt(declared, "migrations")
	if err != nil || len(built) != 1 || built[0].StatementTimeout != 20*time.Minute {
		t.Fatalf("LoadBuilt = %+v, %v; want the migration, unchecked, with its declared 20m", built, err)
	}
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	if _, err := conn.Exec(ctx, "create table things (kind text)"); err != nil {
		t.Fatal(err)
	}
	if err := ExecNonTransactional(ctx, conn, built[0], nil); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("ExecNonTransactional = %v, want a refusal containing %q", err, want)
	}
	if got := indexState(t, ctx, conn, "things_kind"); got != (relation{}) {
		t.Errorf("after the refusal things_kind is %+v, want no relation of that name: the build ran", got)
	}
	if status := conn.PgConn().TxStatus(); status != 'I' {
		t.Errorf("after the refusal the session's transaction status is %q, want idle", status)
	}
	control := built[0]
	control.StatementTimeout = 0
	if err := ExecNonTransactional(ctx, conn, control, nil); err != nil {
		t.Fatalf("control: ExecNonTransactional of the build declaring nothing = %v, want the index built", err)
	}
	if got := indexState(t, ctx, conn, "things_kind"); !got.Index || !got.Valid {
		t.Fatalf("control: things_kind = %+v, want a valid index", got)
	}
}

// connect opens one connection to url and closes it when t ends. The URL is the caller's, since
// testpg.URL makes a database of its own at each call and a test's two connections share one.
func connect(t *testing.T, ctx context.Context, url string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

// goUntilCleanup runs f on a goroutine of its own under a context that t's cleanup cancels, and
// returns where f's result comes. The cleanup then waits for f to return. Cleanups run
// last-registered first, so a connection that f uses and that the test opened before this call
// (connect, whose cleanup closes it) is closed only once f is done with it, however the test ends:
// a test that fails while f still runs would otherwise close the connection under it, which pgx
// does not allow and the race detector reports. f must end when its context ends: where f waits
// for something an earlier-registered cleanup releases, the two cleanups deadlock, so register
// that one after this call. The cleanup's wait for f has no bound of its own, and takes no
// testwait wait as the package's other cleanups do: a testwait wait asks once and fails after a
// test has given up, and the cleanups behind this one would then close f's connection while f is
// still returning from its cancel, which is the race this helper removes.
func goUntilCleanup[T any](t testing.TB, ctx context.Context, f func(context.Context) T) <-chan T {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	result := make(chan T, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		result <- f(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-finished
	})
	return result
}

// A concurrent build clears each timeout the server supports, then restores it. PostgreSQL 16 has
// no transaction_timeout; 17 and later do, and must still have that setting cleared and restored.
func TestConcurrentBuildRestoresTimeoutsSupportedByServer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	var transactionTimeout *string
	if err := conn.QueryRow(ctx, `select current_setting('transaction_timeout', true)`).Scan(&transactionTimeout); err != nil {
		t.Fatal(err)
	}
	if _, err := currentSettings(ctx, conn, []string{"pgmigrate_missing_setting"}); err == nil {
		t.Fatal("an unknown setting other than transaction_timeout was silently skipped")
	}
	if _, err := conn.Exec(ctx, `create table timeout_items (id integer);
		create function check_concurrent_timeouts() returns event_trigger language plpgsql as $$
		begin
			if current_setting('statement_timeout') <> '0'
				or coalesce(current_setting('transaction_timeout', true), '0') <> '0' then
				raise exception 'build timeout settings not cleared';
			end if;
		end $$;
		create event trigger check_concurrent_timeouts on ddl_command_start
			when tag in ('CREATE INDEX') execute function check_concurrent_timeouts();
		set statement_timeout = '7min'`); err != nil {
		t.Fatal(err)
	}
	if transactionTimeout != nil {
		if _, err := conn.Exec(ctx, `set transaction_timeout = '8min'`); err != nil {
			t.Fatal(err)
		}
	}
	migration := Migration{Name: "0001_timeout.up.sql", SQL: "create index concurrently if not exists timeout_items_id on timeout_items (id)", NonTransactional: true}
	if err := ExecNonTransactional(ctx, conn, migration, nil); err != nil {
		t.Fatalf("build on server with transaction_timeout=%v: %v", transactionTimeout, err)
	}
	var statementTimeout string
	var restoredTransactionTimeout *string
	if err := conn.QueryRow(ctx, `select current_setting('statement_timeout'), current_setting('transaction_timeout', true)`).Scan(&statementTimeout, &restoredTransactionTimeout); err != nil {
		t.Fatal(err)
	}
	if statementTimeout != "7min" {
		t.Errorf("statement_timeout = %q, want 7min", statementTimeout)
	}
	if transactionTimeout == nil && restoredTransactionTimeout != nil {
		t.Errorf("server gained transaction_timeout: %q", *restoredTransactionTimeout)
	}
	if transactionTimeout != nil && (restoredTransactionTimeout == nil || *restoredTransactionTimeout != "8min") {
		t.Errorf("transaction_timeout = %v, want 8min", restoredTransactionTimeout)
	}
}

// ExecNonTransactional builds the index with lock_timeout at IndexBuildLockTimeout, five minutes,
// the build's bound and not LockTimeout's five seconds, each text setting at its value
// (textSettings), session_authorization, role and search_path at the values that RESET gives them
// (resetSettings), and statement_timeout and transaction_timeout at 0 and client_min_messages at
// error (indexBuildSettings), whatever the session set, and gives the session each setting back
// after, its own lock_timeout of 123ms among them. The event trigger fails the build where one of
// them differs: it compares search_path, role, current_user and session_user with what the
// connection read when it was new, before the session set each of them to another value. The
// session sets session_authorization to the role other and role to group, a role that other is a
// member of.
// Each role takes the name of the test's own database, which is random, since a role spans the
// cluster that every test shares.
func TestExecNonTransactionalBuildsAnIndexAndRestoresTimeout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	admin := connect(t, ctx, url)
	group, other := config.Database+"_group", config.Database+"_other"
	if _, err := admin.Exec(ctx, "create role "+group+"; create role "+other+" in role "+group); err != nil {
		t.Fatal(err)
	}
	// Registered before conn connects, so conn closes first.
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "drop role "+other+", "+group); err != nil {
			t.Errorf("drop the test's roles: %v", err)
		}
	})
	conn := connect(t, ctx, url)
	// format writes into the event trigger's body the values that conn reads now, when it is new.
	if _, err := conn.Exec(ctx, `create table things (kind text);
		create schema x;
		do $do$ begin
			execute format($f$create function check_build_settings() returns event_trigger language plpgsql as $fn$
			begin
				if current_setting('lock_timeout') <> '5min' or current_setting('standard_conforming_strings') <> 'on'
					or current_setting('backslash_quote') <> 'safe_encoding' or current_setting('client_encoding') <> 'UTF8'
					or current_setting('client_min_messages') <> 'error' or current_setting('statement_timeout') <> '0'
					or current_setting('transaction_timeout') <> '0'
					or current_setting('search_path') <> %L or current_setting('role') <> %L
					or current_user <> %L or session_user <> %L then
					raise exception 'build ran without its session settings: search_path %%, role %%, current_user %%, session_user %%, client_min_messages %%, statement_timeout %%, transaction_timeout %%',
						current_setting('search_path'), current_setting('role'), current_user, session_user, current_setting('client_min_messages'),
						current_setting('statement_timeout'), current_setting('transaction_timeout');
				end if;
			end $fn$$f$, current_setting('search_path'), current_setting('role'), current_user, session_user);
		end $do$;
		create event trigger check_build_settings on ddl_command_start when tag in ('CREATE INDEX') execute function check_build_settings();
		set lock_timeout = '123ms'; set standard_conforming_strings = off; set backslash_quote = off; set client_encoding = 'SJIS';
		set client_min_messages = warning; set statement_timeout = '7min'; set transaction_timeout = '8min';
		set session authorization `+other+`; set role `+group+`; set search_path = x`); err != nil {
		t.Fatal(err)
	}
	migration := Migration{Name: "0001_index.up.sql", SQL: "create index concurrently if not exists things_kind on things (kind)", NonTransactional: true}
	if err := ExecNonTransactional(ctx, conn, migration, nil); err != nil {
		t.Fatal(err)
	}
	if err := ExecNonTransactional(ctx, conn, migration, nil); err != nil {
		t.Fatalf("idempotent retry: %v", err)
	}
	// The session's search_path is x again, so the index's name carries its schema.
	var valid bool
	if err := conn.QueryRow(ctx, "select indisvalid from pg_index where indexrelid = 'public.things_kind'::regclass").Scan(&valid); err != nil || !valid {
		t.Fatalf("index valid = %v, %v", valid, err)
	}
	for _, restored := range []setting{
		{"lock_timeout", "123ms"},
		{"standard_conforming_strings", "off"},
		{"backslash_quote", "off"},
		{"client_encoding", "SJIS"},
		{"client_min_messages", "warning"},
		{"statement_timeout", "7min"},
		{"transaction_timeout", "8min"},
		{"session_authorization", other},
		{"role", group},
		{"search_path", "x"},
	} {
		var value string
		if err := conn.QueryRow(ctx, "select current_setting($1)", restored.name).Scan(&value); err != nil || value != restored.value {
			t.Errorf("%s = %q, %v; want %q, as the session set it", restored.name, value, err, restored.value)
		}
	}
	var currentUser, sessionUser string
	if err := conn.QueryRow(ctx, "select current_user::text, session_user::text").Scan(&currentUser, &sessionUser); err != nil || currentUser != group || sessionUser != other {
		t.Errorf("current_user %q and session_user %q, %v; want %q and %q, as the session set them", currentUser, sessionUser, err, group, other)
	}
}

// ExecNonTransactional gives session_authorization and role back in that order, each as its own
// statement, so a caller that signed in as one login and then took a role of its own keeps both its
// session_user and its current_user. Setting session_authorization ends a SET ROLE, and a single
// select does not promise the order its set_config calls run in, so giving role back inside one
// select beside session_authorization could leave current_user at the login. Each role takes the
// name of the test's own database, which is random, since a role spans the cluster that every test
// shares, and the roles are dropped after.
//
// PostgreSQL 18 runs a select's set_config calls in the order they are listed, so this row also
// passes on a single select that lists session_authorization first: it checks the order of the
// restore, not its split into separate statements.
//
// Control: swap the restore to give role back before session_authorization (two separate statements
// with role first, or one select with role first) and this row fails: session_user stays the login,
// but current_user falls back to it.
func TestExecNonTransactionalRestoresSessionAuthorizationBeforeRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	config, err := pgx.ParseConfig(url)
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	admin := connect(t, ctx, url)
	login, grp := config.Database+"_login", config.Database+"_grp"
	if _, err := admin.Exec(ctx, "create role "+login+" login; create role "+grp+"; grant "+grp+" to "+login); err != nil {
		t.Fatal(err)
	}
	// Registered before conn connects, so conn closes first.
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "drop role "+login+", "+grp); err != nil {
			t.Errorf("drop the test's roles: %v", err)
		}
	})
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, "create table things (kind text); set session authorization "+login+"; set role "+grp); err != nil {
		t.Fatal(err)
	}
	if err := ExecNonTransactional(ctx, conn, indexMigration(), nil); err != nil {
		t.Fatal(err)
	}
	var currentUser, sessionUser string
	if err := conn.QueryRow(ctx, "select current_user::text, session_user::text").Scan(&currentUser, &sessionUser); err != nil {
		t.Fatal(err)
	}
	if sessionUser != login || currentUser != grp {
		t.Errorf("current_user %q and session_user %q; want %q and %q: the restore did not give session_authorization back before role", currentUser, sessionUser, grp, login)
	}
}

// relation is one relation of pg_class as indexState read it: its oid, whether it is an index,
// whether that index is valid and the table it is on. The zero relation is no relation of that
// name at all, since pg_class never gives a relation oid 0.
type relation struct {
	OID   uint32
	Index bool
	Valid bool
	Table string
}

// indexState reads the one relation of the given name in the public schema, the zero relation
// when there is none.
func indexState(t *testing.T, ctx context.Context, conn *pgx.Conn, name string) relation {
	t.Helper()
	var got relation
	var kind string
	var indisvalid *bool
	var onTable *string
	err := conn.QueryRow(ctx, `select c.oid, c.relkind, i.indisvalid, t.relname from pg_class c
		left join pg_index i on i.indexrelid = c.oid
		left join pg_class t on t.oid = i.indrelid
		where c.relname = $1 and c.relnamespace = 'public'::regnamespace`, name).Scan(&got.OID, &kind, &indisvalid, &onTable)
	if errors.Is(err, pgx.ErrNoRows) {
		return relation{}
	}
	if err != nil {
		t.Fatalf("read relation %s: %v", name, err)
	}
	got.Index = kind == "i"
	if indisvalid != nil {
		got.Valid = *indisvalid
	}
	if onTable != nil {
		got.Table = *onTable
	}
	return got
}

func indexMigration() Migration {
	return Migration{Name: "0001_index.up.sql", SQL: "create index concurrently if not exists things_kind on things (kind)", NonTransactional: true}
}

// uniqueIndexMigration is indexMigration's build of things_kind made unique.
func uniqueIndexMigration() Migration {
	return Migration{Name: "0001_unique.up.sql", SQL: "create unique index concurrently if not exists things_kind on things (kind)", NonTransactional: true}
}

// indexUnique reads whether the index of the given name in the public schema is unique, which
// indexState does not read: its fixtures compare the INVALID unique index leaveInvalidIndex makes
// with relations that carry no uniqueness.
func indexUnique(t *testing.T, ctx context.Context, conn *pgx.Conn, name string) bool {
	t.Helper()
	var unique bool
	if err := conn.QueryRow(ctx, `select i.indisunique from pg_index i join pg_class c on c.oid = i.indexrelid
		where c.relname = $1 and c.relnamespace = 'public'::regnamespace`, name).Scan(&unique); err != nil {
		t.Fatalf("read whether %s is unique: %v", name, err)
	}
	return unique
}

// refusesADuplicate inserts a row of things whose kind is already there and reports whether
// Postgres refused it as a unique violation, which only a unique index on kind gives.
func refusesADuplicate(t *testing.T, ctx context.Context, conn *pgx.Conn, kind string) bool {
	t.Helper()
	_, err := conn.Exec(ctx, "insert into things values ($1)", kind)
	var pgErr *pgconn.PgError
	if err != nil && !(errors.As(err, &pgErr) && pgErr.Code == uniqueViolation) {
		t.Fatalf("insert a second %q into things: %v, want a unique violation or nothing", kind, err)
	}
	return err != nil
}

// dropMigration is the marked concurrent drop of things_kind, the index indexMigration builds.
func dropMigration() Migration {
	return Migration{Name: "0002_drop.up.sql", SQL: "drop index concurrently if exists things_kind", NonTransactional: true}
}

// leaveInvalidIndex leaves a real INVALID index of the given name on the given table, the way a
// failed concurrent build does: a UNIQUE concurrent build over duplicate rows fails at once.
func leaveInvalidIndex(t *testing.T, ctx context.Context, conn *pgx.Conn, name, table, column string) relation {
	t.Helper()
	if _, err := conn.Exec(ctx, "create unique index concurrently "+name+" on "+table+" ("+column+")"); err == nil {
		t.Fatalf("unique index %s accepted duplicate rows", name)
	}
	got := indexState(t, ctx, conn, name)
	if want := (relation{OID: got.OID, Index: true, Table: table}); got.OID == 0 || got != want {
		t.Fatalf("fixture %s = %+v, want an INVALID index on %s", name, got, table)
	}
	t.Logf("fixture: pg_index %s = %+v", name, got)
	return got
}

// A build the runner itself started and lost to lock_timeout leaves an INVALID index of the
// migration's own name on the migration's own table. The next attempt must drop it and build again.
//
// The first attempt builds under a Locking whose Timeout and IndexBuildTimeout are 300 ms, so
// Postgres cancels the build behind the held write at 300 ms rather than at production's five
// minutes; the second builds under production's IndexBuildTimeout, since it waits on nothing the
// test holds. Both run on a fake clock, as the retry's pause does: the test moves the fake past
// the pause once RetryLockTimeouts has armed it LockTimeoutRetryPause past the fake's moment, so a
// pause of another length fails the row. The fake is never moved to a lock watch's tick, so no
// watch dials the test's database: a concurrent build waits for each backend there that holds an
// older snapshot, and a watch's would be one.
func TestExecNonTransactionalRebuildsAfterATimedOutBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, "create table things (kind text); insert into things values ('a'), ('b')"); err != nil {
		t.Fatal(err)
	}
	holder := connect(t, ctx, url)
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A write holds a snapshot the concurrent build must wait for, without conflicting with the
	// build's own SHARE UPDATE EXCLUSIVE: the build waits and is cancelled at lock_timeout.
	if _, err := tx.Exec(ctx, "insert into things values ('x')"); err != nil {
		t.Fatal(err)
	}
	migration := indexMigration()
	fake := clocktest.New(time.Unix(0, 0).UTC())
	start := fake.Now()
	// errs holds each attempt's error. The retry's goroutine appends to it, and this one reads it
	// once the armed pause, or the retry's return, says that attempt is done.
	var errs []error
	done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return Locking{Clock: fake}.RetryLockTimeouts(ctx, migration.Name, func(ctx context.Context) error {
			locking := Locking{Clock: fake}
			if len(errs) == 0 {
				locking.Timeout, locking.IndexBuildTimeout = 300*time.Millisecond, 300*time.Millisecond
			}
			err := locking.ExecNonTransactional(ctx, conn, migration, nil)
			errs = append(errs, err)
			return err
		})
	})
	awaitRetryPause(t, fake, done, "RetryLockTimeouts' pause after the first attempt", start.Add(LockTimeoutRetryPause))
	if len(errs) != 1 {
		t.Fatalf("attempts before the pause = %d, want 1", len(errs))
	}
	got := indexState(t, ctx, conn, "things_kind")
	// The oid is the leftover's, read here and compared after the rebuild.
	if want := (relation{OID: got.OID, Index: true, Table: "things"}); got != want {
		t.Fatalf("after attempt 1: things_kind = %+v, want %+v", got, want)
	}
	t.Logf("after attempt 1: things_kind = %+v; error %v", got, errs[0])
	leftover := got.OID
	if rollback := tx.Rollback(ctx); rollback != nil {
		t.Fatal(rollback)
	}
	fake.Advance(LockTimeoutRetryPause)
	runErr := testwait.Receive(t, "RetryLockTimeouts to return after the attempt that follows its pause", done)
	if runErr != nil {
		t.Fatalf("RetryLockTimeouts = %v, want nil after the leftover is dropped and the index built again", runErr)
	}
	if attempts := len(errs); attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	got = indexState(t, ctx, conn, "things_kind")
	if want := (relation{OID: got.OID, Index: true, Valid: true, Table: "things"}); got != want {
		t.Fatalf("things_kind = %+v, want %+v", got, want)
	}
	if got.OID == leftover {
		t.Fatalf("things_kind oid %d is the leftover's: it was revalidated, not rebuilt", got.OID)
	}
}

// A unique build the runner started and lost to lock_timeout, the interruption a boot meets
// behind a long write, leaves an INVALID unique index of the migration's own name on its table,
// and the next attempt ends with one valid unique index there: it drops the leftover and builds
// the index again, so the index it leaves is not the leftover, and that index refuses a second row
// of one kind. The first attempt runs under a Locking whose Timeout and IndexBuildTimeout are
// 300 ms, on a fake clock the test never moves, so no lock watch dials the database
// (TestExecNonTransactionalRebuildsAfterATimedOutBuild says why); the second runs under
// production's bounds once the write has ended. The control is a runner that reads an INVALID
// index of its own name as built: its rerun returns nil over the leftover, which stays INVALID.
func TestExecNonTransactionalRebuildsAUniqueIndexAfterAnInterruptedBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, "create table things (kind text); insert into things values ('a'), ('b')"); err != nil {
		t.Fatal(err)
	}
	holder := connect(t, ctx, url)
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The write's lock on things conflicts with none the build takes, and the build waits for the
	// write to end before it reads the table, so lock_timeout cancels the build in that wait.
	if _, err := tx.Exec(ctx, "insert into things values ('x')"); err != nil {
		t.Fatal(err)
	}
	interrupted := Locking{Clock: clocktest.New(time.Unix(0, 0).UTC()), Timeout: 300 * time.Millisecond, IndexBuildTimeout: 300 * time.Millisecond}
	err = interrupted.ExecNonTransactional(ctx, conn, uniqueIndexMigration(), nil)
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Fatalf("the interrupted build = %v, want a *LockTimeoutError", err)
	}
	leftover := indexState(t, ctx, conn, "things_kind")
	if want := (relation{OID: leftover.OID, Index: true, Table: "things"}); leftover != want || !indexUnique(t, ctx, conn, "things_kind") {
		t.Fatalf("after the interrupted build things_kind = %+v, want an INVALID unique index on things", leftover)
	}
	t.Logf("after the interrupted build: things_kind = %+v; error %v", leftover, err)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ExecNonTransactional(ctx, conn, uniqueIndexMigration(), nil); err != nil {
		t.Fatalf("the rerun = %v, want nil after it drops its own leftover and builds again", err)
	}
	got := indexState(t, ctx, conn, "things_kind")
	if want := (relation{OID: got.OID, Index: true, Valid: true, Table: "things"}); got != want {
		t.Fatalf("after the rerun things_kind = %+v, want %+v", got, want)
	}
	if got.OID == leftover.OID {
		t.Fatalf("things_kind oid %d is the leftover's: the rerun kept it rather than build it again", got.OID)
	}
	var indexes int
	if err := conn.QueryRow(ctx, "select count(*) from pg_index where indrelid = 'things'::regclass").Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if indexes != 1 || !indexUnique(t, ctx, conn, "things_kind") || !refusesADuplicate(t, ctx, conn, "a") {
		t.Fatalf("things holds %d indexes, want one: things_kind, unique, refusing a second 'a'", indexes)
	}
}

// A concurrent build outwaits a transaction that holds an older snapshot for longer than
// LockTimeout, as a serving pod's search statement, of up to 15 s, does: under the zero Locking's
// build bound, IndexBuildLockTimeout, RetryLockTimeouts' first attempt waits the holder out and
// returns nil, leaving the index VALID. The holder is one statement that sleeps on a session of
// its own, holding its snapshot until the test cancels it; the build starts once pg_stat_activity
// shows the holder inside its sleep (wait_event PgSleep) with that snapshot (backend_xmin), and
// waits for it as a ShareLock on the holder's virtualxid, as it would for a search. The first row
// lets the holder go only once pg_locks shows the build still waiting on that virtualxid for longer
// than LockTimeout by the database's own clock (clock_timestamp() - waitstart), and with
// RetryLockTimeouts not yet returned: so the build outwaited a snapshot held past LockTimeout, and
// returned only after the holder ended. That first row reads no span of the test's clock: a holder
// that slept a fixed span let a slow start of the build use up most of it, and the build then
// waited less than LockTimeout with nothing wrong. The control is a second row under an
// IndexBuildTimeout of 5 s,
// LockTimeout's length: its first attempt gives up on that virtualxid wait, queued behind the
// holder, which the test lets go only after that, with a *LockTimeoutError naming the index
// build's 5s, and leaves the build's INVALID index. Each row gets one attempt: an attempt that
// fails cancels the retry's context, so the retry returns in its pause rather than try again, and
// the error that comes back is the first attempt's. The rows run in parallel, each on a database of
// its own, since a build waits for the older snapshots of its own database alone. Both run on the
// wall clock: the control's lock watch reads every 200 ms, a 25th of 5 s, on connections opened
// before the build, and the control requires its error to name the virtualxid wait exactly where a
// reading returned it (lockWaitReadings), since a loaded database can outlast those 5 s. The only
// span the control reads of the wall clock is a lower bound, that the build waited at least its 5 s,
// which load lengthens.
func TestAConcurrentBuildOutwaitsASnapshotHeldPastLockTimeout(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		locking Locking
		// givesUp says the row's build bound ends before the test lets the holder go.
		givesUp bool
	}{
		{"the zero Locking", Locking{}, false},
		{"control: an index build timeout of 5 s", Locking{IndexBuildTimeout: 5 * time.Second}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			url := testpg.URL(t)
			conn := connect(t, ctx, url)
			if _, err := conn.Exec(ctx, "create table things (kind text); insert into things values ('a'), ('b')"); err != nil {
				t.Fatal(err)
			}
			observer := connect(t, ctx, url)
			holder := connect(t, ctx, url)
			holderPID := holder.PgConn().PID()
			held := make(chan error, 1)
			go func() {
				_, err := holder.Exec(context.Background(), "select pg_sleep(3600)")
				held <- err
			}()
			release := func(ctx context.Context) error {
				_, err := observer.Exec(ctx, "select pg_cancel_backend($1)", holderPID)
				return err
			}
			// Registered after connect's, so it runs before the observer's and the holder's
			// connections close; it lets go a holder the row did not let go itself.
			t.Cleanup(func() {
				if err := release(context.Background()); err != nil {
					t.Errorf("let the holder go: %v", err)
				}
				err := testwait.Receive(t, "the holder's statement to end once let go", held)
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != queryCanceled {
					t.Errorf("the holder's statement ended with %v, want SQLSTATE %s, the cancel that lets it go", err, queryCanceled)
				}
			})
			testwait.Until(t, "the holder's statement to sleep holding its snapshot", func() (string, bool) {
				var xmin *string
				err := observer.QueryRow(ctx, "select backend_xmin::text from pg_stat_activity where pid = $1 and wait_event = 'PgSleep'", holderPID).Scan(&xmin)
				if err != nil {
					return err.Error(), false
				}
				if xmin == nil {
					return "no backend_xmin", false
				}
				return *xmin, true
			})
			migration := indexMigration()
			// The control row's watch must read the build's wait inside its 5 s, which Postgres
			// ends on the wall clock: its connections are opened before the build, so no dial
			// falls inside that window, and each is traced (lockWaitReadings), so the row requires
			// the error to name the wait exactly where a reading returned it.
			locking := row.locking
			readings := &lockWaitReadings{}
			if row.givesUp {
				locking.WatchConn = preOpenedWatchConn(t, ctx, url, 3, readings)
			}
			var attempts []error
			started := time.Now()
			done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
				retryCtx, endRetry := context.WithCancel(ctx)
				defer endRetry()
				return locking.RetryLockTimeouts(retryCtx, migration.Name, func(ctx context.Context) error {
					err := locking.ExecNonTransactional(ctx, conn, migration, nil)
					attempts = append(attempts, err)
					if err != nil {
						endRetry()
					}
					return err
				})
			})
			if !row.givesUp {
				buildPID := conn.PgConn().PID()
				testwait.Until(t, fmt.Sprintf("the build to wait on the holder's snapshot for longer than LockTimeout (%v) by the database's clock", LockTimeout), func() (string, bool) {
					select {
					case err := <-done:
						t.Fatalf("RetryLockTimeouts returned %v before the build had waited on the holder past LockTimeout", err)
					default:
					}
					var waited string
					var past bool
					err := observer.QueryRow(ctx, `select coalesce(w::text, 'not waiting'), coalesce(w > $2 * interval '1 millisecond', false)
						from (select (select clock_timestamp() - waitstart from pg_locks
							where pid = $1 and not granted and locktype = 'virtualxid'
							and virtualxid = (select virtualxid from pg_locks where pid = $3 and granted and locktype = 'virtualxid')) as w) as build`,
						buildPID, LockTimeout.Milliseconds(), holderPID).Scan(&waited, &past)
					if err != nil {
						t.Fatal(err)
					}
					return waited, past
				})
				select {
				case err := <-done:
					t.Fatalf("RetryLockTimeouts returned %v while the holder still held its snapshot", err)
				default:
				}
				if err := release(ctx); err != nil {
					t.Fatalf("let the holder go: %v", err)
				}
				err := testwait.Receive(t, "RetryLockTimeouts to return once the holder was let go", done)
				t.Logf("RetryLockTimeouts returned %s after it began: %v", time.Since(started).Round(time.Millisecond), err)
				if len(attempts) != 1 {
					t.Fatalf("%d attempts ran, want 1: %v", len(attempts), attempts)
				}
				if err != nil {
					t.Fatalf("RetryLockTimeouts = %v, want nil: a build under %v outwaits a snapshot held past LockTimeout", err, locking.indexBuildTimeout())
				}
				got := indexState(t, ctx, conn, "things_kind")
				if want := (relation{OID: got.OID, Index: true, Valid: true, Table: "things"}); got != want {
					t.Errorf("things_kind = %+v, want %+v", got, want)
				}
				return
			}
			err := testwait.Receive(t, "RetryLockTimeouts to give up on the holder's snapshot", done)
			waited := time.Since(started)
			t.Logf("RetryLockTimeouts returned after %s: %v", waited.Round(time.Millisecond), err)
			if len(attempts) != 1 {
				t.Fatalf("%d attempts ran, want 1: %v", len(attempts), attempts)
			}
			got := indexState(t, ctx, conn, "things_kind")
			var timedOut *LockTimeoutError
			if !errors.As(err, &timedOut) {
				t.Fatalf("RetryLockTimeouts = %v, want a *LockTimeoutError: a build under %v gives up on a snapshot held until after it", err, locking.IndexBuildTimeout)
			}
			if timedOut.Timeout != locking.IndexBuildTimeout || !timedOut.NonTransactional || timedOut.FirstLock {
				t.Errorf("the error's Timeout is %v, NonTransactional %v and FirstLock %v, want %v, true and false", timedOut.Timeout, timedOut.NonTransactional, timedOut.FirstLock, locking.IndexBuildTimeout)
			}
			if readings.returned.Load() == 0 {
				requireNoWaitRead(t, timedOut, fmt.Sprintf("the build gave up at its %v on the wall clock", locking.IndexBuildTimeout))
			} else if fromDequeueReading(timedOut.Wait, readings.returned.Load()) {
				if timedOut.Wait.LockType != "virtualxid" {
					t.Errorf("the error's wait is %+v, want a virtualxid wait", timedOut.Wait)
				}
				t.Logf("the one reading of the watch's connections that returned the wait named no holder, as one taken as Postgres dequeued the build does")
			} else if wait := timedOut.Wait; wait == nil || wait.LockType != "virtualxid" || !slices.ContainsFunc(wait.Holders, func(s Session) bool { return s.PID == holderPID }) {
				t.Errorf("the error's wait is %+v (watch error %v), want a virtualxid wait queued behind the holder, pid %d, which a reading of the watch's connections returned", wait, timedOut.WatchErr, holderPID)
			}
			if want := "(the index build's 5s)"; !strings.Contains(err.Error(), want) {
				t.Errorf("error %q does not name the build's bound as %q", err, want)
			}
			// A lower bound only: load lengthens the wait, so this cannot flake.
			if waited < locking.IndexBuildTimeout {
				t.Errorf("the build gave up after %s, want at least its %v", waited, locking.IndexBuildTimeout)
			}
			if want := (relation{OID: got.OID, Index: true, Table: "things"}); got.OID == 0 || got != want {
				t.Errorf("things_kind = %+v, want the INVALID index the timed-out build left", got)
			}
		})
	}
}

// A Locking's WatchConn is where the lock watch and a holder's diagnosis take the connection they
// read on, and the call's signIn is then not read: each row's signIn fails the watch if it is
// called. A concurrent build waits behind a writer's open transaction under an IndexBuildTimeout of
// 2 s on the wall clock, whose watch reads every 80 ms, and gives up at that bound. The test closes
// the build's connection before it calls DiagnoseLockTimeout, as a caller must after releasing
// its locks. Before that call, the diagnosis is still pending.
//   - Where WatchConn gives a connection, one of the row's own to the row's database opened before
//     the build, the watch reads on it: where a reading on it returned the wait, the error names
//     the virtualxid wait queued behind the writer, and the writer's diagnosis, read on a second
//     connection WatchConn gives. Each connection WatchConn gave is released once, after it was
//     closed. Postgres ends the build at 2 s on the wall clock, and on a loaded database no reading
//     may return inside that: the error then names no wait, as LockTimeoutError documents, and the
//     row requires the watch to have asked WatchConn for its connection.
//   - Where WatchConn answers an error, the watch reads nothing: the error names no wait and holds
//     WatchConn's error as the watch's, and the build still gives up at its own bound, so a
//     WatchConn that fails fails no statement.
//
// The control is a watchExec that dials a connection of its own whatever WatchConn: WatchConn is
// then never asked, and the row's signIn, which that dial calls, fails the watch. Omitting
// DiagnoseLockTimeout leaves the diagnosis empty and gives only the watch's connection, so the
// diagnosis and connection-count assertions fail.
func TestAWatchConnIsWhereTheLockWatchReads(t *testing.T) {
	t.Parallel()
	errNoConnection := errors.New("no connection for the lock watch")
	for _, row := range []struct {
		name string
		// gives says WatchConn gives a connection rather than answer errNoConnection.
		gives bool
	}{
		{"a connection it gives", true},
		{"a connection it cannot give", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			url := testpg.URL(t)
			conn := connect(t, ctx, url)
			if _, err := conn.Exec(ctx, "create table things (kind text); insert into things values ('a'), ('b')"); err != nil {
				t.Fatal(err)
			}
			writer := connect(t, ctx, url)
			writing, err := writer.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// A write holds a snapshot the concurrent build must wait for, as in
			// TestExecNonTransactionalRebuildsAfterATimedOutBuild.
			if _, err := writing.Exec(ctx, "insert into things values ('x')"); err != nil {
				t.Fatal(err)
			}
			writerPID := writer.PgConn().PID()
			// gave counts the connections WatchConn gave, released the releases of them, and
			// releasedOpen names each release of a connection still open. The watch's goroutine
			// and then the diagnosis, once the watch has stopped, call them. The connections are
			// opened before the build, so no dial falls inside its 2 s, and each is traced
			// (lockWaitReadings): a reading on a loaded database can land after the build gave up,
			// and the row requires the error to name the wait exactly where a reading returned it.
			var mu sync.Mutex
			var gave, released int
			var releasedOpen []uint32
			readings := &lockWaitReadings{}
			given := preOpenedWatchConn(t, ctx, url, 3, readings)
			locking := Locking{IndexBuildTimeout: 2 * time.Second, WatchConn: func(ctx context.Context) (*pgx.Conn, func(), error) {
				if !row.gives {
					return nil, nil, errNoConnection
				}
				watched, _, err := given(ctx)
				if err != nil {
					return nil, nil, err
				}
				mu.Lock()
				gave++
				mu.Unlock()
				return watched, func() {
					mu.Lock()
					defer mu.Unlock()
					released++
					if !watched.IsClosed() {
						releasedOpen = append(releasedOpen, watched.PgConn().PID())
					}
				}, nil
			}}
			signIn := func(context.Context, *pgx.ConnConfig) error {
				return errors.New("signIn was read though the Locking's WatchConn is set")
			}
			err = locking.ExecNonTransactional(ctx, conn, indexMigration(), signIn)
			var timedOut *LockTimeoutError
			if !errors.As(err, &timedOut) {
				t.Fatalf("ExecNonTransactional = %v, want a *LockTimeoutError: the build gives up behind the writer at its own bound", err)
			}
			if timedOut.Diagnoses != nil {
				t.Errorf("the error's diagnoses before the build connection is closed are %q, want none", timedOut.Diagnoses)
			}
			if err := conn.Close(ctx); err != nil {
				t.Fatalf("close the build connection before diagnosis: %v", err)
			}
			DiagnoseLockTimeout(ctx, err)
			if !row.gives {
				if timedOut.Wait != nil || !errors.Is(timedOut.WatchErr, errNoConnection) || timedOut.Diagnoses != nil {
					t.Errorf("the error's wait is %+v, its watch error %v and its diagnoses %q; want no wait, %v and none", timedOut.Wait, timedOut.WatchErr, timedOut.Diagnoses, errNoConnection)
				}
				if !strings.Contains(err.Error(), errNoConnection.Error()) {
					t.Errorf("error %q does not say why the watch read nothing (%v)", err, errNoConnection)
				}
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if released != gave || len(releasedOpen) != 0 {
				t.Errorf("WatchConn gave %d connections, %d were released and %v released while open; want each released once it was closed", gave, released, releasedOpen)
			}
			if readings.returned.Load() == 0 {
				if gave < 1 {
					t.Errorf("WatchConn gave no connection: the watch did not ask it for the connection it reads on")
				}
				requireNoWaitRead(t, timedOut, fmt.Sprintf("the build gave up at its %v on the wall clock", locking.IndexBuildTimeout))
				return
			}
			if fromDequeueReading(timedOut.Wait, readings.returned.Load()) {
				if timedOut.Wait.LockType != "virtualxid" {
					t.Errorf("the error's wait is %+v, want a virtualxid wait", timedOut.Wait)
				}
				t.Logf("the one reading on WatchConn's connections that returned the wait named no holder, as one taken as Postgres dequeued the build does")
				return
			}
			if wait := timedOut.Wait; wait == nil || wait.LockType != "virtualxid" || !slices.ContainsFunc(wait.Holders, func(s Session) bool { return s.PID == writerPID }) {
				t.Errorf("the error's wait is %+v (watch error %v), want a virtualxid wait queued behind the writer, pid %d, which a reading on WatchConn's connection returned", wait, timedOut.WatchErr, writerPID)
			}
			if want := fmt.Sprintf("diagnosis of pid %d", writerPID); len(timedOut.Diagnoses) != 1 || !strings.HasPrefix(timedOut.Diagnoses[0], want) {
				t.Errorf("the error's diagnoses are %q, want one starting %q, read on WatchConn's connection", timedOut.Diagnoses, want)
			}
			if gave < 2 {
				t.Errorf("WatchConn gave %d connections, want at least two, the watch's and the diagnosis's", gave)
			}
		})
	}
}

// A build killed outside the runner leaves the same INVALID index of the migration's own name;
// one ExecNonTransactional drops it and builds again.
func TestExecNonTransactionalDropsTheLeftoverOfAKilledBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	if _, err := conn.Exec(ctx, "create table things (kind text); insert into things values ('same'), ('same')"); err != nil {
		t.Fatal(err)
	}
	leftover := leaveInvalidIndex(t, ctx, conn, "things_kind", "things", "kind")
	if err := ExecNonTransactional(ctx, conn, indexMigration(), nil); err != nil {
		t.Fatalf("ExecNonTransactional = %v, want nil after dropping its own leftover", err)
	}
	got := indexState(t, ctx, conn, "things_kind")
	if want := (relation{OID: got.OID, Index: true, Valid: true, Table: "things"}); got != want {
		t.Fatalf("things_kind = %+v, want %+v", got, want)
	}
	if got.OID == leftover.OID {
		t.Fatalf("things_kind oid %d is the leftover's: it was revalidated, not rebuilt", got.OID)
	}
}

// The runner drops only an index that is its own: its name, on its own table. Anything else of
// that name is a relation it did not build, and it refuses, naming the relation and the way out
// that relation leaves: another table's index can be dropped concurrently, a table cannot.
func TestExecNonTransactionalRefusesAnIndexItDidNotBuild(t *testing.T) {
	t.Parallel()
	// Every refusal names the relation; the remedy is each case's own, so the subtest brings it.
	refusal := func(t *testing.T, conn *pgx.Conn, remedy ...string) {
		t.Helper()
		err := ExecNonTransactional(context.Background(), conn, indexMigration(), nil)
		if err == nil || !strings.Contains(err.Error(), "things_kind") {
			t.Fatalf("ExecNonTransactional = %v, want a refusal naming things_kind", err)
		}
		for _, want := range remedy {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("refusal %q does not carry %q", err, want)
			}
		}
	}
	t.Run("an INVALID index of the migration's name on another table", func(t *testing.T) {
		ctx := context.Background()
		conn := connect(t, ctx, testpg.URL(t))
		if _, err := conn.Exec(ctx, `create table things (kind text); insert into things values ('a');
			create table others (kind text); insert into others values ('same'), ('same')`); err != nil {
			t.Fatal(err)
		}
		before := leaveInvalidIndex(t, ctx, conn, "things_kind", "others", "kind")
		refusal(t, conn, "is an INVALID index on another table", `DROP INDEX CONCURRENTLY "public"."things_kind"`)
		if got := indexState(t, ctx, conn, "things_kind"); got != before {
			t.Fatalf("things_kind = %+v, want the INVALID index on others untouched (%+v)", got, before)
		}
	})
	t.Run("a valid index of the migration's name on another table", func(t *testing.T) {
		ctx := context.Background()
		conn := connect(t, ctx, testpg.URL(t))
		if _, err := conn.Exec(ctx, `create table things (kind text);
			create table others (kind text); create index things_kind on others (kind)`); err != nil {
			t.Fatal(err)
		}
		before := indexState(t, ctx, conn, "things_kind")
		if want := (relation{OID: before.OID, Index: true, Valid: true, Table: "others"}); before.OID == 0 || before != want {
			t.Fatalf("fixture things_kind = %+v, want a valid index on others", before)
		}
		refusal(t, conn, "is a VALID index on another table", `DROP INDEX CONCURRENTLY "public"."things_kind"`)
		if got := indexState(t, ctx, conn, "things_kind"); got != before {
			t.Fatalf("things_kind = %+v, want the valid index on others untouched (%+v)", got, before)
		}
	})
	t.Run("a non-index relation of the migration's name", func(t *testing.T) {
		ctx := context.Background()
		conn := connect(t, ctx, testpg.URL(t))
		if _, err := conn.Exec(ctx, "create table things (kind text); create table things_kind (x int)"); err != nil {
			t.Fatal(err)
		}
		before := indexState(t, ctx, conn, "things_kind")
		if want := (relation{OID: before.OID}); before.OID == 0 || before != want {
			t.Fatalf("fixture things_kind = %+v, want a plain table of its own oid", before)
		}
		refusal(t, conn, `relkind "r"`, "Rename or remove")
		if got := indexState(t, ctx, conn, "things_kind"); got != before {
			t.Fatalf("things_kind = %+v, want the table things_kind still there (%+v)", got, before)
		}
	})
}

// A unique build whose name a valid index on its own table already holds, with no uniqueness, is
// refused by name: the build's IF NOT EXISTS would skip over that index, and the migration would
// count as applied with no unique index built. The refusal leaves that index as it was and names
// the DROP INDEX CONCURRENTLY that clears the way. The control is a valid unique index of that
// name, the index the migration builds, already built, which the build skips.
func TestExecNonTransactionalRefusesANonUniqueIndexOfAUniqueBuildsName(t *testing.T) {
	t.Parallel()
	t.Run("a valid index that is not unique", func(t *testing.T) {
		ctx := context.Background()
		conn := connect(t, ctx, testpg.URL(t))
		if _, err := conn.Exec(ctx, "create table things (kind text); create index things_kind on things (kind)"); err != nil {
			t.Fatal(err)
		}
		before := indexState(t, ctx, conn, "things_kind")
		err := ExecNonTransactional(ctx, conn, uniqueIndexMigration(), nil)
		if err == nil || !strings.Contains(err.Error(), "is a VALID index that is not UNIQUE") || !strings.Contains(err.Error(), `DROP INDEX CONCURRENTLY "public"."things_kind"`) {
			t.Fatalf("ExecNonTransactional = %v, want a refusal naming the index that is not unique and its DROP INDEX CONCURRENTLY", err)
		}
		if got := indexState(t, ctx, conn, "things_kind"); got != before || indexUnique(t, ctx, conn, "things_kind") {
			t.Fatalf("things_kind = %+v, want the plain index untouched (%+v)", got, before)
		}
	})
	t.Run("control: a valid unique index of that name", func(t *testing.T) {
		ctx := context.Background()
		conn := connect(t, ctx, testpg.URL(t))
		if _, err := conn.Exec(ctx, "create table things (kind text); create unique index things_kind on things (kind)"); err != nil {
			t.Fatal(err)
		}
		before := indexState(t, ctx, conn, "things_kind")
		if err := ExecNonTransactional(ctx, conn, uniqueIndexMigration(), nil); err != nil {
			t.Fatalf("ExecNonTransactional = %v, want nil: the unique index of its name is the one it builds", err)
		}
		if got := indexState(t, ctx, conn, "things_kind"); got != before {
			t.Fatalf("things_kind = %+v, want the unique index skipped as built (%+v)", got, before)
		}
	})
}

// An INVALID index of another name is another migration's or another operator's business: the
// runner neither drops it nor refuses over it, and its own build goes through.
func TestExecNonTransactionalLeavesAnIndexOfAnotherNameAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	if _, err := conn.Exec(ctx, "create table things (kind text, other text); insert into things values ('a', 'same'), ('b', 'same')"); err != nil {
		t.Fatal(err)
	}
	other := leaveInvalidIndex(t, ctx, conn, "things_other", "things", "other")
	if err := ExecNonTransactional(ctx, conn, indexMigration(), nil); err != nil {
		t.Fatalf("ExecNonTransactional = %v, want nil: the INVALID index is not the migration's", err)
	}
	got := indexState(t, ctx, conn, "things_kind")
	if want := (relation{OID: got.OID, Index: true, Valid: true, Table: "things"}); got != want {
		t.Fatalf("things_kind = %+v, want %+v", got, want)
	}
	if left := indexState(t, ctx, conn, "things_other"); left != other {
		t.Fatalf("things_other = %+v, want the INVALID index untouched (%+v)", left, other)
	}
}

// The statement IndexBuild writes is one concurrentIndex admits, and concurrentIndex reads from it
// the index and the table the build hands the runner without parsing: so a build drops the
// leftover and checks the relation of the name its statement builds. The names include ones that
// need quoting, which Postgres would otherwise fold to lower case or refuse.
func TestAnIndexBuildsStatementNamesWhatItsBuildHolds(t *testing.T) {
	t.Parallel()
	for _, build := range []IndexBuild{
		{Name: "plain", Schema: "public", Table: "things", Index: "things_kind", Definition: "(kind)"},
		{Name: "no schema", Table: "things", Index: "things_kind", Definition: "using btree (kind) where kind <> ''"},
		{Name: "quoted", Schema: "Odd Schema", Table: `Th"ings`, Index: "Things Kind", Definition: "using hnsw ((subvector(embedding, 1, 1024)::halfvec(1024)) halfvec_cosine_ops)\n\t\twith (m = 48, ef_construction = 400)"},
	} {
		t.Run(build.Name, func(t *testing.T) {
			t.Parallel()
			migration, held := build.migration()
			if migration.Name != build.Name || !migration.NonTransactional {
				t.Fatalf("migration = %+v, want one named %q and marked non-transactional", migration, build.Name)
			}
			parsed, err := concurrentIndex(migration.SQL)
			if err != nil {
				t.Fatalf("concurrentIndex(%q) = %v, want the build admitted", migration.SQL, err)
			}
			if parsed != held {
				t.Fatalf("concurrentIndex(%q) = %+v, want %+v, what the build hands the runner", migration.SQL, parsed, held)
			}
		})
	}
}

// ExecIndexBuildOutlivingCancel drops the INVALID leftover of its own index, builds the index, and
// skips it on a second run, as ExecNonTransactional does for the migration that holds the same
// statement.
//
// A build that outlived its context gives the session's settings back within
// diagnosisCleanupTimeout (1 s) on the Locking's clock, and a loaded database can take longer than
// that over the restore's statements: the restore then fails, and with it the build. That bound
// is TestExecNonTransactionalOutlivingCancelBoundsItsRestore's verdict, on a fake clock it moves.
// Here the Locking's clock is a fake the row never moves, so the bound never ends the restore and
// the row reads only the drop, the build and the skip, whatever the database's speed. The lock
// watch then never reads, which no verdict here needs.
func TestExecIndexBuildDropsItsLeftoverAndBuilds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	if _, err := conn.Exec(ctx, "create table things (kind text); insert into things values ('same'), ('same')"); err != nil {
		t.Fatal(err)
	}
	leftover := leaveInvalidIndex(t, ctx, conn, "things_kind", "things", "kind")
	build := IndexBuild{Name: "things_kind build", Schema: "public", Table: "things", Index: "things_kind", Definition: "(kind)"}
	locking := Locking{Clock: clocktest.New(time.Unix(0, 0).UTC())}
	sent := 0
	for range 2 {
		if err := locking.ExecIndexBuildOutlivingCancel(ctx, conn, build, nil, func() { sent++ }); err != nil {
			t.Fatalf("ExecIndexBuildOutlivingCancel = %v, want nil", err)
		}
	}
	got := indexState(t, ctx, conn, "things_kind")
	if want := (relation{OID: got.OID, Index: true, Valid: true, Table: "things"}); got != want {
		t.Fatalf("things_kind = %+v, want %+v", got, want)
	}
	if got.OID == leftover.OID {
		t.Fatalf("things_kind oid %d is the leftover's: it was revalidated, not rebuilt", got.OID)
	}
	if sent != 2 {
		t.Fatalf("sent was called %d times, want 2, once before each run's statement", sent)
	}
}

// The statement IndexDrop writes is one concurrentIndex admits, as a drop: so ExecIndexDrop runs
// exactly the statement a marked migration's drop of the same index runs, with nothing read from
// its text. The names include ones that need quoting, which Postgres would otherwise fold to lower
// case or refuse, and a drop with no schema, which finds its index on RESET's search_path.
func TestAnIndexDropsStatementIsADropConcurrentIndexAdmits(t *testing.T) {
	t.Parallel()
	for _, drop := range []IndexDrop{
		{Name: "plain", Schema: "public", Index: "things_kind"},
		{Name: "no schema", Index: "things_kind"},
		{Name: "quoted", Schema: "Odd Schema", Index: `Things "Kind"`},
	} {
		t.Run(drop.Name, func(t *testing.T) {
			t.Parallel()
			migration, held := drop.migration()
			if migration.Name != drop.Name || !migration.NonTransactional {
				t.Fatalf("migration = %+v, want one named %q and marked non-transactional", migration, drop.Name)
			}
			parsed, err := concurrentIndex(migration.SQL)
			if err != nil {
				t.Fatalf("concurrentIndex(%q) = %v, want the drop admitted", migration.SQL, err)
			}
			if parsed != held || !held.Drop {
				t.Fatalf("concurrentIndex(%q) = %+v, want %+v, a drop, what the drop hands the runner", migration.SQL, parsed, held)
			}
		})
	}
}

// ExecIndexDrop drops its index under the index build's bound, as ExecNonTransactional drops one
// for a marked migration: behind a holder of SHARE UPDATE EXCLUSIVE on the table it gives up at
// the Locking's IndexBuildTimeout, 300 ms here, with a *LockTimeoutError marked Drop and
// CallerRetries that names that bound, and drops nothing; once the holder has ended, the next
// attempt drops the index, and an attempt after that finds none and returns nil. The table's
// other index stands throughout. The Locking's clock is a fake the row never moves, so the lock
// watch never dials the database.
func TestExecIndexDropDropsItsIndexAndGivesUpAtTheIndexBuildBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, "create table things (kind text, other text); create index things_kind on things (kind); create index things_other on things (other)"); err != nil {
		t.Fatal(err)
	}
	kind, other := indexState(t, ctx, conn, "things_kind"), indexState(t, ctx, conn, "things_other")
	holder := connect(t, ctx, url)
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, "lock table things in share update exclusive mode"); err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Unix(0, 0).UTC())
	drop := IndexDrop{Name: "things_kind retirement", Schema: "public", Index: "things_kind"}
	short := Locking{IndexBuildTimeout: 300 * time.Millisecond, Clock: fake}
	err = short.ExecIndexDrop(ctx, conn, drop, nil)
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) || timedOut.Timeout != short.IndexBuildTimeout || !timedOut.Drop || !timedOut.CallerRetries {
		t.Fatalf("ExecIndexDrop behind the holder = %v, want a *LockTimeoutError marked Drop and CallerRetries whose Timeout is %v", err, short.IndexBuildTimeout)
	}
	if want := "(the concurrent drop's 300ms)"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not name the drop's bound as %q", err, want)
	}
	if got := indexState(t, ctx, conn, "things_kind"); got != kind {
		t.Fatalf("after the timed-out drop things_kind = %+v, want it as it was (%+v): the drop waited for its lock before it touched the index", got, kind)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for _, run := range []string{"the drop once the holder has ended", "the drop again, once the index is gone"} {
		if err := (Locking{Clock: fake}).ExecIndexDrop(ctx, conn, drop, nil); err != nil {
			t.Fatalf("%s: ExecIndexDrop = %v, want nil", run, err)
		}
		if got := indexState(t, ctx, conn, "things_kind"); got != (relation{}) {
			t.Fatalf("after %s things_kind is %+v, want no relation of that name", run, got)
		}
		if got := indexState(t, ctx, conn, "things_other"); got.OID == 0 || got != other {
			t.Fatalf("after %s things_other is %+v, want it untouched (%+v)", run, got, other)
		}
	}
}

// An IndexDrop's Before runs on the drop's own session once that session's settings are pinned and
// its lock_timeout is the drop's bound, just before the drop is sent, so its caller's last check
// of the catalog comes after every other step of the call. An error from Before is ExecIndexDrop's
// answer as it is, and the drop is not sent: the index stands as it was, and the session's settings
// are given back. Where Before answers nil, the drop runs.
func TestExecIndexDropRunsBeforeOnItsSessionJustBeforeTheDrop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, "create table things (kind text); create index things_kind on things (kind)"); err != nil {
		t.Fatal(err)
	}
	kind := indexState(t, ctx, conn, "things_kind")
	var callerTimeout string
	if err := conn.QueryRow(ctx, "select current_setting('lock_timeout')").Scan(&callerTimeout); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("the caller's last check refused the drop")
	var seenTimeout string
	var seenPID uint32
	drop := IndexDrop{Name: "things_kind retirement", Schema: "public", Index: "things_kind",
		Before: func(ctx context.Context, on *pgx.Conn) error {
			seenPID = on.PgConn().PID()
			if err := on.QueryRow(ctx, "select current_setting('lock_timeout')").Scan(&seenTimeout); err != nil {
				return err
			}
			return refused
		}}
	locking := Locking{IndexBuildTimeout: 300 * time.Millisecond, Clock: clocktest.New(time.Unix(0, 0).UTC())}
	if err := locking.ExecIndexDrop(ctx, conn, drop, nil); !errors.Is(err, refused) {
		t.Fatalf("ExecIndexDrop with a Before that refuses = %v, want Before's error", err)
	}
	if seenPID != conn.PgConn().PID() {
		t.Fatalf("Before ran on backend %d, want the drop's own session %d", seenPID, conn.PgConn().PID())
	}
	if seenTimeout != "300ms" {
		t.Fatalf("Before saw lock_timeout %q, want the drop's bound 300ms, set before it runs", seenTimeout)
	}
	if got := indexState(t, ctx, conn, "things_kind"); got != kind {
		t.Fatalf("after a refused drop things_kind = %+v, want it as it was (%+v)", got, kind)
	}
	var restored string
	if err := conn.QueryRow(ctx, "select current_setting('lock_timeout')").Scan(&restored); err != nil || restored != callerTimeout {
		t.Fatalf("after a refused drop the session's lock_timeout is %q (%v), want the caller's %q given back", restored, err, callerTimeout)
	}
	drop.Before = func(context.Context, *pgx.Conn) error { return nil }
	if err := locking.ExecIndexDrop(ctx, conn, drop, nil); err != nil {
		t.Fatalf("ExecIndexDrop with a Before that answers nil = %v, want nil", err)
	}
	if got := indexState(t, ctx, conn, "things_kind"); got != (relation{}) {
		t.Fatalf("after the drop things_kind is %+v, want no relation of that name", got)
	}
}

// The DROP of the runner's own leftover takes locks too. One that outlasts lock_timeout must come
// back as a *LockTimeoutError, which is what RetryLockTimeouts finds with errors.As and retries,
// and it must be the drop's own: the error carries the wrapping only the drop adds. The drop waits
// under the index build's bound, and the error names the IndexBuildTimeout of the Locking it ran
// under, here 300 ms, at which Postgres cancels the drop behind the holder rather than at
// production's five minutes. The Locking's clock is a fake the row never moves, so the lock watch
// never dials the test's database, whose backend would be one more that a concurrent drop waits
// for.
func TestExecNonTransactionalReportsADropTimeoutAsALockTimeoutError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, "create table things (kind text); insert into things values ('same'), ('same')"); err != nil {
		t.Fatal(err)
	}
	leaveInvalidIndex(t, ctx, conn, "things_kind", "things", "kind")
	holder := connect(t, ctx, url)
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback(context.Background()) })
	// DROP INDEX CONCURRENTLY needs SHARE UPDATE EXCLUSIVE on the table, which this holder has.
	if _, err := tx.Exec(ctx, "lock table things in share update exclusive mode"); err != nil {
		t.Fatal(err)
	}
	short := Locking{Timeout: 300 * time.Millisecond, IndexBuildTimeout: 300 * time.Millisecond, Clock: clocktest.New(time.Unix(0, 0).UTC())}
	err = short.ExecNonTransactional(ctx, conn, indexMigration(), nil)
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) {
		t.Fatalf("ExecNonTransactional = %v, want a *LockTimeoutError from the DROP of the leftover", err)
	}
	if !strings.HasPrefix(err.Error(), "drop the INVALID index") {
		t.Fatalf("error %q is not the one the DROP of the leftover wraps; it came from elsewhere", err)
	}
	if timedOut.Timeout != short.IndexBuildTimeout {
		t.Errorf("the error's Timeout is %v, want %v, the Locking's IndexBuildTimeout the drop ran under", timedOut.Timeout, short.IndexBuildTimeout)
	}
	if want := "(the index build's 300ms)"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not name the Locking's index build timeout as %q", err, want)
	}
}

// ExecNonTransactional runs a marked concurrent drop under the settings it runs a build under and
// gives the session each of them back, its statement_timeout of 45s included. The event trigger
// refuses a drop outside its own default bound of ten minutes or its declared bound of twenty.
// The session sets search_path to x, which holds no things_kind, so a drop that resolved its name
// under the session's search_path would drop nothing: the index is gone only because the drop
// ran under the search_path that RESET gives (resetSettings). A drop builds nothing, so the
// session's maintenance_work_mem and max_parallel_maintenance_workers are its own on return too.
// The second run is the retry after a version record that failed: IF EXISTS finds no index of
// that name, so it drops nothing and returns nil, and things_other stands through both runs.
func TestExecNonTransactionalDropsAnIndexAndRestoresTheSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	if _, err := conn.Exec(ctx, `create table things (kind text, other text);
		create index things_kind on things (kind); create index things_other on things (other);
		create schema x;
		create function check_drop_timeout() returns event_trigger language plpgsql as $fn$
		begin
			if current_setting('statement_timeout') <> current_setting('pgmigrate_test.drop_statement_timeout') then
				raise exception 'drop ran with statement_timeout %, want %',
					current_setting('statement_timeout'), current_setting('pgmigrate_test.drop_statement_timeout');
			end if;
		end $fn$;
		create event trigger check_drop_timeout on ddl_command_start when tag in ('DROP INDEX') execute function check_drop_timeout();
		set statement_timeout = '45s'; set lock_timeout = '123ms'; set standard_conforming_strings = off; set backslash_quote = off; set client_encoding = 'SJIS';
		set maintenance_work_mem = '7MB'; set max_parallel_maintenance_workers = 3; set search_path = x`); err != nil {
		t.Fatal(err)
	}
	other := indexState(t, ctx, conn, "things_other")
	for _, run := range []struct {
		name    string
		bound   time.Duration
		setting string
	}{
		{"the drop", 0, "10min"},
		{"the drop again, once the index is gone", 20 * time.Minute, "20min"},
	} {
		if _, err := conn.Exec(ctx, `select set_config('pgmigrate_test.drop_statement_timeout', $1, false)`, run.setting); err != nil {
			t.Fatal(err)
		}
		migration := dropMigration()
		migration.StatementTimeout = run.bound
		if err := ExecNonTransactional(ctx, conn, migration, nil); err != nil {
			t.Fatalf("%s: ExecNonTransactional = %v, want nil", run.name, err)
		}
		if got := indexState(t, ctx, conn, "things_kind"); got != (relation{}) {
			t.Errorf("after %s things_kind is %+v, want no relation of that name", run.name, got)
		}
		if got := indexState(t, ctx, conn, "things_other"); got.OID == 0 || got != other {
			t.Errorf("after %s things_other is %+v, want it untouched (%+v)", run.name, got, other)
		}
		for _, restored := range []setting{
			{"lock_timeout", "123ms"},
			{"statement_timeout", "45s"},
			{"standard_conforming_strings", "off"},
			{"backslash_quote", "off"},
			{"client_encoding", "SJIS"},
			{"maintenance_work_mem", "7MB"},
			{"max_parallel_maintenance_workers", "3"},
			{"search_path", "x"},
		} {
			var value string
			if err := conn.QueryRow(ctx, "select current_setting($1)", restored.name).Scan(&value); err != nil || value != restored.value {
				t.Errorf("after %s %s = %q, %v; want %q, as the session set it", run.name, restored.name, value, err, restored.value)
			}
		}
	}
}

// A concurrent drop marks its index INVALID, and commits that, before it waits for the
// transactions that hold a lock on its table. One that gives up in that wait leaves the index
// standing, INVALID, and the next attempt's drop, the same statement, finishes it. The holder's
// transaction has read things, as a request's does, so it holds ACCESS SHARE on the table, and the
// drop waits for it. The first attempt runs under a Locking whose Timeout is 30 s and whose
// IndexBuildTimeout is 300 ms, while the session's own lock_timeout is 0, no bound at all. The
// drop must give the wait up well before 30 s, a third of it at most: only the IndexBuildTimeout
// that ExecNonTransactional sets for the drop ends the wait there, so a drop that waited under
// Timeout, the bound PinSession sets first, takes 30 s and fails. The error is a
// *LockTimeoutError naming the IndexBuildTimeout, which RetryLockTimeouts tries again. The second
// attempt runs once the holder has ended. Both run on a fake clock the row never moves, so the
// lock watch never dials the row's database.
func TestExecNonTransactionalFinishesAConcurrentDropThatTimedOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, "create table things (kind text); create index things_kind on things (kind); set lock_timeout = 0"); err != nil {
		t.Fatal(err)
	}
	holder := connect(t, ctx, url)
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, "select count(*) from things"); err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Unix(0, 0).UTC())
	short := Locking{Timeout: 30 * time.Second, IndexBuildTimeout: 300 * time.Millisecond, Clock: fake}
	started := time.Now()
	err = short.ExecNonTransactional(ctx, conn, dropMigration(), nil)
	waited := time.Since(started)
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) || timedOut.Timeout != short.IndexBuildTimeout {
		t.Fatalf("ExecNonTransactional = %v, want a *LockTimeoutError whose Timeout is %v, the Locking's IndexBuildTimeout", err, short.IndexBuildTimeout)
	}
	if waited >= short.Timeout/3 {
		t.Fatalf("the drop gave up after %v, want well before the Locking's Timeout of %v: it waited under Timeout, not under the IndexBuildTimeout of %v", waited, short.Timeout, short.IndexBuildTimeout)
	}
	if want := "(the concurrent drop's 300ms)"; !timedOut.Drop || !strings.Contains(err.Error(), want) {
		t.Errorf("error %q, Drop %t, does not name the drop's bound as %q", err, timedOut.Drop, want)
	}
	left := indexState(t, ctx, conn, "things_kind")
	if want := (relation{OID: left.OID, Index: true, Table: "things"}); left.OID == 0 || left != want {
		t.Fatalf("after the timed-out drop things_kind = %+v, want the INVALID index on things it left", left)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := (Locking{Clock: fake}).ExecNonTransactional(ctx, conn, dropMigration(), nil); err != nil {
		t.Fatalf("the next attempt: ExecNonTransactional = %v, want nil", err)
	}
	if got := indexState(t, ctx, conn, "things_kind"); got != (relation{}) {
		t.Fatalf("after the next attempt things_kind = %+v, want no relation of that name", got)
	}
}

// A marked concurrent drop waits for every transaction that holds a lock on its table, as a
// request's transaction that has read the table does, and holds off no new read while it waits:
// it holds SHARE UPDATE EXCLUSIVE on the table, which a read's ACCESS SHARE does not conflict
// with. Each row starts its drop while a holder's open transaction has read things, and waits
// until pg_blocking_pids says the drop waits behind the holder. Then a third session reads things,
// and the row reads whichever comes first: the read ends, or pg_locks shows it waiting on a lock
// (lockwaittest.Waiting). The concurrent drop, run by ExecNonTransactional, lets the read end
// while the drop still waits. The control is a plain drop index, which asks ACCESS EXCLUSIVE on
// the table: the read queues behind that request, which waits behind the holder. Then the holder
// ends, and each drop finishes and leaves no index of its name. The Locking's clock is a fake the
// row never moves, so the lock watch never dials the row's database.
func TestAConcurrentDropHoldsOffNoReadOfItsTable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		drop func(ctx context.Context, conn *pgx.Conn) error
		// readWaits says the third session's read waits behind the drop.
		readWaits bool
	}{
		{"a marked concurrent drop", func(ctx context.Context, conn *pgx.Conn) error {
			return Locking{Clock: clocktest.New(time.Unix(0, 0).UTC())}.ExecNonTransactional(ctx, conn, dropMigration(), nil)
		}, false},
		{"control: a plain drop index", func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, "drop index things_kind")
			return err
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			url := testpg.URL(t)
			conn := connect(t, ctx, url)
			if _, err := conn.Exec(ctx, "create table things (kind text); insert into things values ('a'); create index things_kind on things (kind)"); err != nil {
				t.Fatal(err)
			}
			watcher := connect(t, ctx, url)
			holder := connect(t, ctx, url)
			tx, err := holder.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { tx.Rollback(context.Background()) })
			if _, err := tx.Exec(ctx, "select count(*) from things"); err != nil {
				t.Fatal(err)
			}
			holderPID, dropPID := holder.PgConn().PID(), conn.PgConn().PID()
			dropped := goUntilCleanup(t, ctx, func(ctx context.Context) error { return row.drop(ctx, conn) })
			testwait.Until(t, "the drop to wait behind the holder's read of things", func() (struct{}, bool) {
				select {
				case err := <-dropped:
					t.Fatalf("the drop ended (%v) before it waited behind the holder's read of things", err)
				default:
				}
				var waits bool
				if err := watcher.QueryRow(ctx, "select $2::int = any(pg_blocking_pids($1))", dropPID, holderPID).Scan(&waits); err != nil {
					t.Fatalf("read whether the drop waits behind the holder: %v", err)
				}
				return struct{}{}, waits
			})

			reader := connect(t, ctx, url)
			readerPID := reader.PgConn().PID()
			read := goUntilCleanup(t, ctx, func(ctx context.Context) error {
				_, err := reader.Exec(ctx, "select count(*) from things")
				return err
			})
			ended := testwait.Until(t, "the third session's read of things to end or to wait on a lock", func() (bool, bool) {
				select {
				case err := <-read:
					if err != nil {
						t.Fatalf("the third session's read of things: %v", err)
					}
					return true, true
				default:
				}
				var waits bool
				if err := watcher.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where pid = $1 and `+lockwaittest.Waiting+`)`, readerPID).Scan(&waits); err != nil {
					t.Fatalf("read whether the third session's read waits: %v", err)
				}
				return false, waits
			})
			var dropWaits, readBehindDrop bool
			if err := watcher.QueryRow(ctx, "select $2::int = any(pg_blocking_pids($1)), $4::int = any(pg_blocking_pids($3))",
				dropPID, holderPID, readerPID, dropPID).Scan(&dropWaits, &readBehindDrop); err != nil {
				t.Fatalf("read what the drop and the read wait behind: %v", err)
			}
			switch {
			case !dropWaits:
				t.Errorf("the drop (backend %d) no longer waits behind the holder (backend %d) once the read ended or queued, so the read did not overlap the drop's wait", dropPID, holderPID)
			case row.readWaits && (ended || !readBehindDrop):
				t.Errorf("the read (backend %d) ended %t and waits behind the drop (backend %d) %t, want it queued behind the plain drop's ACCESS EXCLUSIVE request", readerPID, ended, dropPID, readBehindDrop)
			case !row.readWaits && !ended:
				t.Errorf("the read (backend %d) waits on a lock while the concurrent drop (backend %d) waits behind the holder, behind the drop %t: the drop holds off a read of its table", readerPID, dropPID, readBehindDrop)
			}

			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the drop to end once the holder ended", dropped); err != nil {
				t.Fatalf("the drop: %v", err)
			}
			if !ended {
				if err := testwait.Receive(t, "the third session's read to end once the drop ended", read); err != nil {
					t.Errorf("the third session's read of things: %v", err)
				}
			}
			if got := indexState(t, ctx, watcher, "things_kind"); got != (relation{}) {
				t.Errorf("after the drop things_kind = %+v, want no relation of that name", got)
			}
		})
	}
}

// concurrentIndex (called by Load) keeps every refusal's exact error text and
// precedence: syntax errors wrap the parser diagnostic; empty or multi-statement files fail the
// single-statement check, and statements that are neither an IndexStmt nor a DropStmt fail the
// statement-kind check, each naming both admitted shapes; a build without CONCURRENTLY or
// IF NOT EXISTS, unique or not, is refused keeping the parsed indexStatement fields, and a unique
// build with both is admitted as one; a drop of anything but one index, a drop with CASCADE and a
// drop without CONCURRENTLY or IF EXISTS are each refused naming the drop's shape; and a parser
// panic maps through concurrentIndexParseError to the panic refusal.
func TestConcurrentIndexKeepsEachRefusal(t *testing.T) {
	t.Parallel()

	const marker = "-- pgmigrate:non-transactional\n"
	makeIndex := func(name string, concurrent, ifNotExists, unique bool, schema, rel string) concurrentStatement {
		idx := indexStatement{
			Idxname:     name,
			Concurrent:  concurrent,
			IfNotExists: ifNotExists,
			Unique:      unique,
		}
		idx.Relation.Schemaname = schema
		idx.Relation.Relname = rel
		return concurrentStatement{Build: idx}
	}
	const (
		count       = "non-transactional migration must contain exactly one statement, CREATE [UNIQUE] INDEX CONCURRENTLY IF NOT EXISTS or DROP INDEX CONCURRENTLY IF EXISTS <one index>"
		kind        = "non-transactional migration must be CREATE [UNIQUE] INDEX CONCURRENTLY IF NOT EXISTS or DROP INDEX CONCURRENTLY IF EXISTS <one index>"
		buildFlags  = "non-transactional migration must be CREATE [UNIQUE] INDEX CONCURRENTLY IF NOT EXISTS"
		dropFlags   = "non-transactional migration must be DROP INDEX CONCURRENTLY IF EXISTS <one index>"
		dropKind    = "non-transactional migration may drop nothing but an index, as DROP INDEX CONCURRENTLY IF EXISTS <one index>"
		dropCount   = "non-transactional migration must drop exactly one index, as DROP INDEX CONCURRENTLY IF EXISTS <one index>"
		dropCascade = "non-transactional migration must drop with RESTRICT, the default, as DROP INDEX CONCURRENTLY IF EXISTS <one index>; CASCADE drops objects the statement does not name"
	)
	drop := concurrentStatement{Drop: true}

	for _, tc := range []struct {
		name    string
		sql     string
		want    concurrentStatement
		wantErr string
	}{
		{
			name:    "syntax error near on",
			sql:     marker + "create index concurrently if not exists on",
			wantErr: `parse non-transactional migration: syntax error at or near "on"`,
		},
		{
			name:    "syntax error at end of input",
			sql:     marker + "create index concurrently if not exists i on t (",
			wantErr: "parse non-transactional migration: syntax error at end of input",
		},
		{name: "no statement", sql: marker + "-- only a comment\n", wantErr: count},
		{name: "two statements", sql: marker + "create index concurrently if not exists i on t (a); select 1;", wantErr: count},
		{name: "a drop and another statement", sql: marker + "drop index concurrently if exists i; select 1;", wantErr: count},
		{name: "neither an IndexStmt nor a DropStmt", sql: marker + "create table t (a int)", wantErr: kind},
		{
			name:    "unique index without concurrently",
			sql:     marker + "create unique index if not exists i on t (a)",
			want:    makeIndex("i", false, true, true, "", "t"),
			wantErr: buildFlags,
		},
		{
			name:    "without concurrently",
			sql:     marker + "create index if not exists i on t (a)",
			want:    makeIndex("i", false, true, false, "", "t"),
			wantErr: buildFlags,
		},
		{
			name:    "without if not exists",
			sql:     marker + "create index concurrently i on t (a)",
			want:    makeIndex("i", true, false, false, "", "t"),
			wantErr: buildFlags,
		},
		{
			name: "admitted build",
			sql:  marker + "create index concurrently if not exists idx_t_a on s.t (a)",
			want: makeIndex("idx_t_a", true, true, false, "s", "t"),
		},
		{
			name: "admitted unique build",
			sql:  marker + "create unique index concurrently if not exists t_a_b on s.t (a, b)",
			want: makeIndex("t_a_b", true, true, true, "s", "t"),
		},
		{name: "a drop of a table", sql: marker + "drop table if exists t", want: drop, wantErr: dropKind},
		{name: "a drop of two indexes", sql: marker + "drop index concurrently if exists i, j", want: drop, wantErr: dropCount},
		{name: "a drop with cascade", sql: marker + "drop index concurrently if exists i cascade", want: drop, wantErr: dropCascade},
		{name: "a drop without concurrently", sql: marker + "drop index if exists i", want: drop, wantErr: dropFlags},
		{name: "a drop without if exists", sql: marker + "drop index concurrently i", want: drop, wantErr: dropFlags},
		{name: "admitted drop", sql: marker + "drop index concurrently if exists s.i", want: drop},
		{name: "admitted drop with restrict written out", sql: marker + "drop index concurrently if exists i restrict", want: drop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := concurrentIndex(tc.sql)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("concurrentIndex = %+v, %v; want nil error", got, err)
				}
			} else if err == nil || err.Error() != tc.wantErr {
				t.Fatalf("concurrentIndex err = %v, want %q", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("concurrentIndex statement = %+v, want %+v", got, tc.want)
			}
		})
	}

	t.Run("parser panicked", func(t *testing.T) {
		err := concurrentIndexParseError(errParserPanicked)
		const want = "cannot parse non-transactional migration"
		if err == nil || err.Error() != want {
			t.Errorf("concurrentIndexParseError(errParserPanicked) = %v, want %q", err, want)
		}
	})
}
