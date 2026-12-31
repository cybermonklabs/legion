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
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func TestLoadNonTransactionalMigration(t *testing.T) {
	t.Parallel()
	for name, sql := range map[string]string{
		"one index":         "create index concurrently if not exists things_kind on things (kind);",
		"one unique index":  uniqueIndexMigration().SQL,
		"literal semicolon": "create index concurrently if not exists things_kind on things ((kind || ';')); -- ;\n",
		"one dropped index": "drop index concurrently if exists things_kind;",
		"a dropped index qualified by its schema, restrict written out": "drop index concurrently if exists public.things_kind restrict;",
	} {
		t.Run(name, func(t *testing.T) {
			migrations, err := Load(fstest.MapFS{
				"migrations/0001_first.up.sql": {Data: []byte("select 1")},
				"migrations/0002_index.up.sql": {Data: []byte("-- pgmigrate:non-transactional\n" + sql)},
			}, "migrations")
			if err != nil || len(migrations) != 2 ||
				migrations[0].Name != "0001_first.up.sql" || migrations[0].NonTransactional ||
				migrations[1].Name != "0002_index.up.sql" || !migrations[1].NonTransactional {
				t.Fatalf("Load = %+v, %v; want a transactional migration followed by the marked index migration", migrations, err)
			}
		})
	}
}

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

func TestLoadRefusesUnsafeNonTransactionalMigrations(t *testing.T) {
	t.Parallel()
	for name, sql := range map[string]string{
		"two statements":           "create index concurrently if not exists i on things (kind); select 1;",
		"not idempotent":           "create index concurrently i on things (kind);",
		"not concurrent":           "create index if not exists i on things (kind);",
		"unique, not concurrent":   "create unique index if not exists i on things (kind);",
		"unique, not idempotent":   "create unique index concurrently i on things (kind);",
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

func TestExecNonTransactionalRefusesWhatLoadRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, sql          string
		relations, dropped []string
	}{
		{"two statements", "create index concurrently if not exists things_kind on things (kind); create table leaked (id integer);", []string{"things_kind", "leaked"}, nil},
		{"not idempotent", "create index concurrently things_kind on things (kind);", []string{"things_kind"}, nil},
		{"not concurrent", "create index if not exists things_kind on things (kind);", []string{"things_kind"}, nil},
		{"unique, not concurrent", "create unique index if not exists things_kind on things (kind);", []string{"things_kind"}, nil},
		{"unique, not idempotent", "create unique index concurrently things_kind on things (kind);", []string{"things_kind"}, nil},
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

func connect(t *testing.T, ctx context.Context, url string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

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
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "drop role "+other+", "+group); err != nil {
			t.Errorf("drop the test's roles: %v", err)
		}
	})
	conn := connect(t, ctx, url)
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

type relation struct {
	OID   uint32
	Index bool
	Valid bool
	Table string
}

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

func uniqueIndexMigration() Migration {
	return Migration{Name: "0001_unique.up.sql", SQL: "create unique index concurrently if not exists things_kind on things (kind)", NonTransactional: true}
}

func indexUnique(t *testing.T, ctx context.Context, conn *pgx.Conn, name string) bool {
	t.Helper()
	var unique bool
	if err := conn.QueryRow(ctx, `select i.indisunique from pg_index i join pg_class c on c.oid = i.indexrelid
		where c.relname = $1 and c.relnamespace = 'public'::regnamespace`, name).Scan(&unique); err != nil {
		t.Fatalf("read whether %s is unique: %v", name, err)
	}
	return unique
}

func dropMigration() Migration {
	return Migration{Name: "0002_drop.up.sql", SQL: "drop index concurrently if exists things_kind", NonTransactional: true}
}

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

func TestAConcurrentBuildOutwaitsASnapshotHeldPastLockTimeout(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, "create table things (kind text); insert into things values ('a'), ('b')"); err != nil {
		t.Fatal(err)
	}
	observer := connect(t, ctx, url)
	holder := connect(t, ctx, url)
	holderPID, buildPID := holder.PgConn().PID(), conn.PgConn().PID()
	tx, err := holder.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, "select count(*) from things"); err != nil {
		t.Fatalf("hold a snapshot before starting the build: %v", err)
	}
	migration := indexMigration()
	locking := Locking{}
	attempts := 0
	done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		retryCtx, endRetry := context.WithCancel(ctx)
		defer endRetry()
		return locking.RetryLockTimeouts(retryCtx, migration.Name, func(ctx context.Context) error {
			attempts++
			err := locking.ExecNonTransactional(ctx, conn, migration, nil)
			if err != nil {
				endRetry()
			}
			return err
		})
	})
	testwait.Until(t, "the build to wait on the holder's snapshot for longer than LockTimeout", func() (string, bool) {
		select {
		case err := <-done:
			t.Fatalf("the build returned %v before it waited on the snapshot past LockTimeout", err)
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
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("release the older snapshot: %v", err)
	}
	if err := testwait.Receive(t, "the build to finish after the holder released its snapshot", done); err != nil {
		t.Fatalf("the concurrent build did not outwait the older snapshot: %v", err)
	}
	if attempts != 1 {
		t.Errorf("the build needed %d attempts, want one", attempts)
	}
	got := indexState(t, ctx, conn, "things_kind")
	if want := (relation{OID: got.OID, Index: true, Valid: true, Table: "things"}); got != want {
		t.Errorf("things_kind = %+v, want %+v", got, want)
	}
}

func TestAWatchConnIsWhereTheLockWatchReads(t *testing.T) {
	t.Parallel()
	errNoConnection := errors.New("no connection for the lock watch")
	for _, row := range []struct {
		name  string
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
			if _, err := writing.Exec(ctx, "insert into things values ('x')"); err != nil {
				t.Fatal(err)
			}
			writerPID := writer.PgConn().PID()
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

func TestExecNonTransactionalDropsTheLeftoverOfAKilledBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	if _, err := conn.Exec(ctx, "create table things (kind text); insert into things values ('same'), ('same')"); err != nil {
		t.Fatal(err)
	}
	leftover := leaveInvalidIndex(t, ctx, conn, "things_kind", "things", "kind")
	if _, err := conn.Exec(ctx, "delete from things; insert into things values ('a')"); err != nil {
		t.Fatal(err)
	}
	if err := ExecNonTransactional(ctx, conn, uniqueIndexMigration(), nil); err != nil {
		t.Fatalf("ExecNonTransactional = %v, want nil after dropping its own leftover", err)
	}
	got := indexState(t, ctx, conn, "things_kind")
	if want := (relation{OID: got.OID, Index: true, Valid: true, Table: "things"}); got != want {
		t.Fatalf("things_kind = %+v, want %+v", got, want)
	}
	if got.OID == leftover.OID {
		t.Fatalf("things_kind oid %d is the leftover's: it was revalidated, not rebuilt", got.OID)
	}
	_, err := conn.Exec(ctx, "insert into things values ('a')")
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != uniqueViolation {
		t.Errorf("duplicate insert returned %v, want a unique violation from the rebuilt index", err)
	}
}

func TestExecNonTransactionalWithDefersALeftoverAndRunsASentBuildPastCtx(t *testing.T) {
	t.Parallel()
	background := context.Background()
	conn := connect(t, background, testpg.URL(t))
	if _, err := conn.Exec(background, "create table things (kind text); insert into things values ('same'), ('same')"); err != nil {
		t.Fatal(err)
	}
	leftover := leaveInvalidIndex(t, background, conn, "things_kind", "things", "kind")
	if _, err := conn.Exec(background, "set statement_timeout = '45s'"); err != nil {
		t.Fatal(err)
	}
	sent := false
	err := (Locking{}).ExecNonTransactionalWith(background, conn, uniqueIndexMigration(), nil, ExecOptions{Sent: func() { sent = true }, DeferLeftover: true})
	if !errors.Is(err, ErrIndexBuildLeftover) || sent {
		t.Fatalf("the deferring build = %v, sent %t; want ErrIndexBuildLeftover and no statement sent", err, sent)
	}
	if got := indexState(t, background, conn, "things_kind"); got != leftover {
		t.Fatalf("the deferring build left %+v, want the INVALID index untouched (%+v)", got, leftover)
	}
	var timeout string
	if err := conn.QueryRow(background, "show statement_timeout").Scan(&timeout); err != nil || timeout != "45s" {
		t.Fatalf("statement_timeout after deferral = %q, %v; want 45s", timeout, err)
	}
	if _, err := conn.Exec(background, "delete from things; insert into things values ('a')"); err != nil {
		t.Fatal(err)
	}
	ctx, endCtx := context.WithCancel(background)
	defer endCtx()
	if err := (Locking{}).ExecNonTransactionalWith(ctx, conn, uniqueIndexMigration(), nil, ExecOptions{Sent: func() {
		sent = true
		endCtx()
	}}); err != nil {
		t.Fatalf("the build whose ctx ended once its statement was sent = %v, want nil: the statement runs on past ctx's cancel", err)
	}
	if ctx.Err() == nil {
		t.Fatal("ctx did not end at the statement's send: the test proves nothing")
	}
	if got := indexState(t, background, conn, "things_kind"); !sent || !got.Valid || got.OID == leftover.OID {
		t.Errorf("the build sent %t and left %+v; want a valid replacement of %d", sent, got, leftover.OID)
	}
	if err := (Locking{}).ExecNonTransactionalWith(background, conn, uniqueIndexMigration(), nil, ExecOptions{Sent: func() {}, DeferLeftover: true}); err != nil {
		t.Fatalf("the deferring build over a valid index: %v", err)
	}
}

func TestBeforeRunsAfterTheLeftoversDropAndItsErrorLeavesTheBuildUnsent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		exec func(ctx context.Context, conn *pgx.Conn, before func(context.Context, *pgx.Conn) error, sent func()) error
	}{
		{"ExecNonTransactionalWith", func(ctx context.Context, conn *pgx.Conn, before func(context.Context, *pgx.Conn) error, sent func()) error {
			return Locking{}.ExecNonTransactionalWith(ctx, conn, indexMigration(), nil, ExecOptions{Sent: sent, Before: before})
		}},
		{"ExecIndexBuildOutlivingCancel", func(ctx context.Context, conn *pgx.Conn, before func(context.Context, *pgx.Conn) error, sent func()) error {
			build := IndexBuild{Name: "things_kind build", Schema: "public", Table: "things", Index: "things_kind", Definition: "(kind)", Before: before}
			return Locking{}.ExecIndexBuildOutlivingCancel(ctx, conn, build, nil, sent)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			url := testpg.URL(t)
			conn := connect(t, ctx, url)
			if _, err := conn.Exec(ctx, "create table things (kind text); insert into things values ('same'), ('same')"); err != nil {
				t.Fatal(err)
			}
			leaveInvalidIndex(t, ctx, conn, "things_kind", "things", "kind")
			config, err := pgx.ParseConfig(url)
			if err != nil {
				t.Fatal(err)
			}
			var indexStatements []string
			config.Tracer = &watchQueryTracer{onStart: func(sql string) {
				if lowered := strings.ToLower(strings.TrimSpace(sql)); strings.HasPrefix(lowered, "drop index") || strings.HasPrefix(lowered, "create index") {
					indexStatements = append(indexStatements, lowered)
				}
			}}
			traced, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { traced.Close(context.Background()) })
			refused := errors.New("the caller's last check refused the build")
			var sentBefore []string
			leftoverStood := true
			sent := false
			err = row.exec(ctx, traced, func(ctx context.Context, on *pgx.Conn) error {
				sentBefore = slices.Clone(indexStatements)
				if err := on.QueryRow(ctx, "select to_regclass('things_kind') is not null").Scan(&leftoverStood); err != nil {
					return err
				}
				return refused
			}, func() { sent = true })
			if !errors.Is(err, refused) {
				t.Fatalf("the build with a Before that refuses = %v, want Before's error", err)
			}
			if len(sentBefore) != 1 || !strings.HasPrefix(sentBefore[0], `drop index concurrently if exists "public"."things_kind"`) || leftoverStood {
				t.Fatalf("Before ran after the index statements %q, with the leftover standing %t; want it after the leftover's drop alone, with no leftover", sentBefore, leftoverStood)
			}
			if len(indexStatements) != 1 || sent {
				t.Fatalf("the refused build sent the index statements %q, Sent called %t; want the leftover's drop alone and no build", indexStatements, sent)
			}
			if got := indexState(t, ctx, traced, "things_kind"); got != (relation{}) {
				t.Fatalf("after the refused build things_kind is %+v, want no relation of that name", got)
			}
		})
	}
}

func TestExecNonTransactionalRefusesAnIndexItDidNotBuild(t *testing.T) {
	t.Parallel()
	refusal := func(t *testing.T, conn *pgx.Conn, remedy ...string) {
		t.Helper()
		for _, exec := range []func(context.Context, *pgx.Conn, Migration, func(context.Context, *pgx.ConnConfig) error) error{
			ExecNonTransactional,
			func(ctx context.Context, conn *pgx.Conn, migration Migration, signIn func(context.Context, *pgx.ConnConfig) error) error {
				return Locking{}.ExecNonTransactionalWith(ctx, conn, migration, signIn, ExecOptions{DeferLeftover: true})
			},
		} {
			err := exec(context.Background(), conn, indexMigration(), nil)
			if err == nil || !strings.Contains(err.Error(), "things_kind") {
				t.Fatalf("concurrent build = %v, want a refusal naming things_kind", err)
			}
			var taken *IndexNameTakenError
			if !errors.As(err, &taken) || taken.Index != "things_kind" {
				t.Fatalf("concurrent build = %v, want an *IndexNameTakenError of the build's index things_kind", err)
			}
			for _, want := range remedy {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("refusal %q does not carry %q", err, want)
				}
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
		var taken *IndexNameTakenError
		if !errors.As(err, &taken) || taken.Index != "things_kind" {
			t.Fatalf("ExecNonTransactional = %v, want an *IndexNameTakenError of the build's index things_kind", err)
		}
		err = Locking{}.ExecNonTransactionalWith(ctx, conn, uniqueIndexMigration(), nil, ExecOptions{DeferLeftover: true})
		if !errors.As(err, &taken) || taken.Index != "things_kind" {
			t.Fatalf("ExecNonTransactionalWith deferring its leftover = %v, want the same *IndexNameTakenError for the non-unique index", err)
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
		if err := (Locking{}).ExecNonTransactionalWith(ctx, conn, uniqueIndexMigration(), nil, ExecOptions{DeferLeftover: true}); err != nil {
			t.Fatalf("ExecNonTransactionalWith deferring its leftover = %v, want the valid unique index skipped as built", err)
		}
		if got := indexState(t, ctx, conn, "things_kind"); got != before {
			t.Fatalf("things_kind = %+v, want the unique index skipped as built (%+v)", got, before)
		}
	})
}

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

func TestExecNonTransactionalWithRunsBeforeOnTheBuildsSessionJustBeforeTheBuild(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	if _, err := conn.Exec(ctx, `create table things (kind integer); insert into things select g % 25 from generate_series(1, 50) g;
		create function sleep_row(i integer) returns boolean language plpgsql immutable as $$ begin perform pg_sleep(0.01); return true; end $$`); err != nil {
		t.Fatal(err)
	}
	leftover := leaveInvalidIndex(t, ctx, conn, "things_kind", "things", "kind")
	config := conn.Config().Copy()
	var indexStatements []string
	config.Tracer = &watchQueryTracer{onStart: func(sql string) {
		if lowered := strings.ToLower(strings.TrimSpace(sql)); strings.HasPrefix(lowered, "drop index") || strings.HasPrefix(lowered, "create index") {
			indexStatements = append(indexStatements, sql)
		}
	}}
	traced, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { traced.Close(context.Background()) })
	conn = traced
	if _, err := conn.Exec(ctx, "set statement_timeout = '45s'"); err != nil {
		t.Fatal(err)
	}
	requireCallerTimeout := func(after string) {
		t.Helper()
		var timeout string
		if err := conn.QueryRow(ctx, "select current_setting('statement_timeout')").Scan(&timeout); err != nil || timeout != "45s" {
			t.Errorf("after %s the session's statement_timeout is %q (%v), want the caller's 45s given back", after, timeout, err)
		}
	}
	migration := Migration{Name: "0001_index.up.sql", SQL: "create index concurrently if not exists things_kind on things (kind) where sleep_row(kind)", NonTransactional: true}
	beforeCalled := false
	err = Locking{}.ExecNonTransactionalWith(ctx, conn, migration, nil, ExecOptions{DeferLeftover: true, Before: func(context.Context, *pgx.Conn) error {
		beforeCalled = true
		return nil
	}})
	if err == nil {
		t.Fatal("ExecNonTransactionalWith over an INVALID index succeeded, want the build deferred")
	}
	if beforeCalled {
		t.Error("before ran while the INVALID leftover stood, want the build deferred before the hook")
	}
	if len(indexStatements) != 0 {
		t.Errorf("deferring the build sent index statements %q, want no drop or build", indexStatements)
	}
	if got := indexState(t, ctx, conn, "things_kind"); got != leftover {
		t.Errorf("after deferring the build things_kind is %+v, want its INVALID leftover untouched (%+v)", got, leftover)
	}
	requireCallerTimeout("a deferred build")
	if err := ExecNonTransactional(ctx, conn, dropMigration(), nil); err != nil {
		t.Fatalf("drop the deferred build's leftover: %v", err)
	}
	refused := errors.New("the caller's last check refused the build")
	var seenPID uint32
	var seenTimeout string
	var leftoverStood bool
	err = Locking{}.ExecNonTransactionalWith(ctx, conn, migration, nil, ExecOptions{DeferLeftover: true, Before: func(ctx context.Context, on *pgx.Conn) error {
		seenPID = on.PgConn().PID()
		if err := on.QueryRow(ctx, "select current_setting('statement_timeout'), to_regclass('things_kind') is not null").Scan(&seenTimeout, &leftoverStood); err != nil {
			return err
		}
		return refused
	}})
	if !errors.Is(err, refused) {
		t.Fatalf("ExecNonTransactionalWith with a Before that refuses = %v, want Before's error", err)
	}
	if seenPID != conn.PgConn().PID() {
		t.Fatalf("before ran on backend %d, want the build's own session %d", seenPID, conn.PgConn().PID())
	}
	if seenTimeout != "0" {
		t.Errorf("before saw statement_timeout %q, want the build's 0, set before it runs", seenTimeout)
	}
	if leftoverStood {
		t.Errorf("before ran while the INVALID things_kind stood, want no leftover when the hook runs")
	}
	if got := indexState(t, ctx, conn, "things_kind"); got != (relation{}) {
		t.Errorf("after a refused build things_kind is %+v, want no relation of that name", got)
	}
	requireCallerTimeout("a refused build")
	for _, run := range []struct {
		name     string
		timeout  string
		canceled bool
	}{
		{"a build that before's statement_timeout ends", "100ms", true},
		{"a build within before's statement_timeout", "1min", false},
	} {
		if err := ExecNonTransactional(ctx, conn, dropMigration(), nil); err != nil {
			t.Fatalf("drop the previous build's leftover: %v", err)
		}
		err := Locking{}.ExecNonTransactionalWith(ctx, conn, migration, nil, ExecOptions{DeferLeftover: true, Before: func(ctx context.Context, on *pgx.Conn) error {
			_, err := on.Exec(ctx, "select set_config('statement_timeout', $1, false)", run.timeout)
			return err
		}})
		var pgErr *pgconn.PgError
		canceled := errors.As(err, &pgErr) && pgErr.Code == queryCanceled
		if canceled != run.canceled || (!run.canceled && err != nil) {
			t.Fatalf("%s: ExecNonTransactionalWith = %v, want SQLSTATE 57014 %t", run.name, err, run.canceled)
		}
		if got := indexState(t, ctx, conn, "things_kind"); !got.Index || got.Valid == run.canceled {
			t.Errorf("after %s things_kind is %+v, want an index, valid %t", run.name, got, !run.canceled)
		}
		requireCallerTimeout(run.name)
	}
}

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
		name     string
		bound    time.Duration
		override time.Duration
		setting  string
	}{
		{"the drop", 0, 0, "10min"},
		{"the declared drop again, once the index is gone", 20 * time.Minute, 0, "20min"},
		{"the drop with a bounded caller", 0, 12 * time.Minute, "12min"},
		{"the declared drop overrides its caller", 20 * time.Minute, 12 * time.Minute, "20min"},
	} {
		if _, err := conn.Exec(ctx, `select set_config('pgmigrate_test.drop_statement_timeout', $1, false)`, run.setting); err != nil {
			t.Fatal(err)
		}
		migration := dropMigration()
		migration.StatementTimeout = run.bound
		if err := (Locking{StatementTimeout: run.override}).ExecNonTransactional(ctx, conn, migration, nil); err != nil {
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

func TestExecNonTransactionalFinishesAConcurrentDropThatTimedOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, `create table things (kind text); create index things_kind on things (kind);
		create function check_drop_lock_timeout() returns event_trigger language plpgsql as $fn$
		begin
			if current_setting('lock_timeout')::interval <> current_setting('pgmigrate_test.drop_lock_timeout')::interval then
				raise exception 'drop ran with lock_timeout %, want %',
					current_setting('lock_timeout'), current_setting('pgmigrate_test.drop_lock_timeout');
			end if;
		end $fn$;
		create event trigger check_drop_lock_timeout on ddl_command_start when tag in ('DROP INDEX') execute function check_drop_lock_timeout();
		set pgmigrate_test.drop_lock_timeout = '300ms'; set lock_timeout = 0`); err != nil {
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
	err = short.ExecNonTransactional(ctx, conn, dropMigration(), nil)
	var timedOut *LockTimeoutError
	if !errors.As(err, &timedOut) || timedOut.Timeout != short.IndexBuildTimeout {
		t.Fatalf("ExecNonTransactional = %v, want a *LockTimeoutError whose Timeout is %v, the Locking's IndexBuildTimeout", err, short.IndexBuildTimeout)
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
	if _, err := conn.Exec(ctx, `select set_config('pgmigrate_test.drop_lock_timeout', $1, false)`, IndexBuildLockTimeout.String()); err != nil {
		t.Fatal(err)
	}
	if err := (Locking{Clock: fake}).ExecNonTransactional(ctx, conn, dropMigration(), nil); err != nil {
		t.Fatalf("the next attempt: ExecNonTransactional = %v, want nil", err)
	}
	if got := indexState(t, ctx, conn, "things_kind"); got != (relation{}) {
		t.Fatalf("after the next attempt things_kind = %+v, want no relation of that name", got)
	}
}

func TestAConcurrentDropHoldsOffNoReadOfItsTable(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := testpg.URL(t)
	conn := connect(t, ctx, url)
	if _, err := conn.Exec(ctx, "create table things (kind text); insert into things values ('a'); create index things_kind on things (kind)"); err != nil {
		t.Fatal(err)
	}
	watcher := connect(t, ctx, url)
	holder := connect(t, ctx, url)
	reader := connect(t, ctx, url)
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, "select count(*) from things"); err != nil {
		t.Fatal(err)
	}
	holderPID, dropPID, readerPID := holder.PgConn().PID(), conn.PgConn().PID(), reader.PgConn().PID()
	locking := Locking{Clock: clocktest.New(time.Unix(0, 0).UTC())}
	dropped := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		return locking.ExecNonTransactional(ctx, conn, dropMigration(), nil)
	})
	testwait.Until(t, "the drop to wait behind the holder's read of things", func() (bool, bool) {
		select {
		case err := <-dropped:
			t.Fatalf("the drop ended before it waited behind the holder: %v", err)
		default:
		}
		var waits bool
		if err := watcher.QueryRow(ctx, "select $2::int = any(pg_blocking_pids($1))", dropPID, holderPID).Scan(&waits); err != nil {
			t.Fatalf("read whether the drop waits behind the holder: %v", err)
		}
		return waits, waits
	})
	read := goUntilCleanup(t, ctx, func(ctx context.Context) error {
		_, err := reader.Exec(ctx, "select count(*) from things")
		return err
	})
	testwait.Until(t, "the third session's read of things to end", func() (bool, bool) {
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
		if waits {
			t.Fatalf("reader %d waits on a lock during the concurrent drop", readerPID)
		}
		return false, false
	})
	var dropWaits bool
	if err := watcher.QueryRow(ctx, "select $2::int = any(pg_blocking_pids($1))", dropPID, holderPID).Scan(&dropWaits); err != nil || !dropWaits {
		t.Fatalf("the drop was not still waiting when the third session's read finished: %t, %v", dropWaits, err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the drop to finish after the holder ended", dropped); err != nil {
		t.Fatalf("the drop: %v", err)
	}
	if got := indexState(t, ctx, watcher, "things_kind"); got != (relation{}) {
		t.Errorf("after the drop things_kind = %+v, want no relation of that name", got)
	}
}
