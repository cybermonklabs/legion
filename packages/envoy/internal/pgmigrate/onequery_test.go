package pgmigrate

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	oneQueryLock     = 77
	oneQueryVersions = "example_versions"
)

var oneQueryFixture = `create table things (id integer); create table others (id integer);
	create table example_versions (version bigint primary key, applied_at timestamptz not null default now(), ` + IdentityColumns + `);`

func oneQueryMigration(sql string) Migration {
	return Migration{Version: 1, Name: "0001_it's_one.up.sql", SQL: sql, Checksum: strings.Repeat("ab", 32), OneQuery: true}
}

func scanned[T any](t *testing.T, ctx context.Context, conn *pgx.Conn, query string, args ...any) (value T) {
	t.Helper()
	if err := conn.QueryRow(ctx, query, args...).Scan(&value); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return value
}

func oneQueryState(t *testing.T, ctx context.Context, observer *pgx.Conn, pid uint32) (applied, recorded bool, locks int) {
	t.Helper()
	if err := observer.QueryRow(ctx, `select exists (select from pg_attribute where attrelid = 'things'::regclass and attname = 'seen'),
			exists (select from example_versions where version = 1 and name = '0001_it''s_one.up.sql'),
			(select count(*) from pg_locks where pid = $1 and locktype in ('relation', 'advisory'))`, pid).Scan(&applied, &recorded, &locks); err != nil {
		t.Fatal(err)
	}
	return applied, recorded, locks
}

func TestAMigrationInOneQueryIsMadeWholeOrLeavesNoLock(t *testing.T) {
	t.Parallel()
	const change = "alter table things add column seen integer"
	for name, row := range map[string]struct {
		before, sql, refusal string
	}{
		"it is applied and recorded":            {"", change + " -- the last line has no end", ""},
		"a statement takes too long":            {"", change + "; select pg_sleep(1);", "statement timeout"},
		"two statements take too long together": {"", change + "; select pg_sleep(0.12); select pg_sleep(0.12);", "statement timeout"},
		"its own statement fails":               {"", change + "; select 1/0;", "division by zero"},
		"its record writes no row":              {"create rule none as on insert to example_versions do instead nothing", change, "wrote 0 rows, want 1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, url := testwait.Context(t), testpg.URL(t)
			runner, observer := connect(t, ctx, url), connect(t, ctx, url)
			if _, err := observer.Exec(ctx, oneQueryFixture+row.before); err != nil {
				t.Fatal(err)
			}
			migration := oneQueryMigration(row.sql)
			tables, err := FirstLockTables(ctx, runner, migration.SQL)
			if err != nil {
				t.Fatal(err)
			}
			_, err = runner.Exec(ctx, Locking{Timeout: FirstLockTimeout}.oneQueryText(tables, oneQueryLock, oneQueryVersions, migration))
			applied, recorded, locks := oneQueryState(t, ctx, observer, runner.PgConn().PID())
			if locks != 0 {
				t.Errorf("the runner's session holds %d locks after its query, before it sends another one, want none", locks)
			}
			if want := row.refusal == ""; applied != want || recorded != want {
				t.Errorf("the column is there: %t, the record is there: %t, want %t for both", applied, recorded, want)
			}
			if row.refusal == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Fatalf("the query = %v, want an error with %q", err, row.refusal)
			}

			if _, err := runner.Exec(ctx, "rollback"); err != nil {
				t.Fatal(err)
			}
			err = Locking{RetryBudget: time.Millisecond}.ExecOneQuery(ctx, runner, oneQueryLock, oneQueryVersions, migration)
			if err == nil || !strings.Contains(err.Error(), row.refusal) {
				t.Errorf("ExecOneQuery = %v, want an error with %q", err, row.refusal)
			}
			if status := runner.PgConn().TxStatus(); status != 'I' {
				t.Errorf("ExecOneQuery left its connection in the transaction status %q, want none open", status)
			}
		})
	}
}

func TestAMigrationInOneQueryKeepsNoReadWaiting(t *testing.T) {
	t.Parallel()
	const hidden = `do $$ begin execute 'alter table others add column seen integer'; end $$; alter table things add column seen integer;`
	for name, row := range map[string]struct{ held, sql string }{
		"a table that its text names":         {"things", "alter table things add column seen integer"},
		"a table that its text does not name": {"others", hidden},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, url := testwait.Context(t), testpg.URL(t)
			runner, reader, observer := connect(t, ctx, url), connect(t, ctx, url), connect(t, ctx, url)
			if _, err := observer.Exec(ctx, oneQueryFixture); err != nil {
				t.Fatal(err)
			}
			held, err := connect(t, ctx, url).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer held.Rollback(ctx)
			if _, err := held.Exec(ctx, "select from "+row.held); err != nil {
				t.Fatal(err)
			}
			done := goUntilCleanup(t, ctx, func(ctx context.Context) error {
				return Locking{}.ExecOneQuery(ctx, runner, oneQueryLock, oneQueryVersions, oneQueryMigration(row.sql))
			})
			if _, err := reader.Exec(ctx, "set lock_timeout = '1s'"); err != nil {
				t.Fatal(err)
			}
			for began := time.Now(); time.Since(began) < 3*time.Second; testwait.Pause(5 * time.Millisecond) {
				if _, err := reader.Exec(ctx, "select from "+row.held); err != nil {
					t.Fatalf("a read behind the migration, which waits for a read that has not ended: %v", err)
				}
			}
			select {
			case err := <-done:
				t.Fatalf("the migration ended while its table was held: %v", err)
			default:
			}
			if err := held.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the migration to go on", done); err != nil {
				t.Fatal(err)
			}
			if applied, recorded, locks := oneQueryState(t, ctx, observer, runner.PgConn().PID()); !applied || !recorded || locks != 0 {
				t.Errorf("the column is there: %t, the record is there: %t, with %d locks left, want both and no lock", applied, recorded, locks)
			}
		})
	}
}

func TestAMigrationInOneQueryNamesTheSessionThatKeepsItWaiting(t *testing.T) {
	t.Parallel()
	ctx, url := testwait.Context(t), testpg.URL(t)
	runner, observer, holder := connect(t, ctx, url), connect(t, ctx, url), connect(t, ctx, url)
	if _, err := observer.Exec(ctx, oneQueryFixture); err != nil {
		t.Fatal(err)
	}
	for lock, row := range map[string]struct{ statement, waited string }{
		"the table":                    {"select from things", "NOWAIT"},
		"the advisory lock of the run": {"select pg_advisory_xact_lock(77)", oneQueryLockTimeout.String()},
	} {
		held, err := holder.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := held.Exec(ctx, "set local application_name = 'example-holder'; "+row.statement); err != nil {
			t.Fatal(err)
		}
		err = Locking{Timeout: 100 * time.Millisecond, RetryBudget: time.Millisecond}.ExecOneQuery(ctx, runner, oneQueryLock, oneQueryVersions, oneQueryMigration("alter table things add column seen integer"))
		if err == nil || !strings.Contains(err.Error(), "example-holder") {
			t.Errorf("with %s held, ExecOneQuery = %v, want an error that names its holder", lock, err)
		} else if !strings.Contains(err.Error(), row.waited) || strings.Contains(err.Error(), "lock watch") {
			t.Errorf("with %s held, ExecOneQuery = %v, want %q for how it waited, and no word of a lock watch, which it does not have", lock, err, row.waited)
		}
		if err := held.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if left := scanned[string](t, ctx, runner, "show lock_timeout"); left != "0" {
		t.Errorf("ExecOneQuery left the lock_timeout %s on its session, want none: the runner's next transaction waits longer", left)
	}
}

func TestTheOneQueryMarkerIsReadOnTheFirstLineAndByNoOtherRunner(t *testing.T) {
	t.Parallel()
	load := func(sql string) (Migration, error) {
		migrations, err := Load(fstest.MapFS{"migrations/0001_first.up.sql": file(sql)}, "migrations")
		if err != nil {
			return Migration{}, err
		}
		return migrations[0], nil
	}
	marked, err := load(OneQueryMarker + "\nselect 1;")
	if err != nil || !marked.OneQuery {
		t.Fatalf("Load of a marked file = %+v, %v, want OneQuery", marked, err)
	}
	if _, err := load("-- a header\n" + OneQueryMarker + "\nselect 1;"); err == nil || !strings.Contains(err.Error(), "0001_first.up.sql line 2") {
		t.Errorf("Load of a file with the marker on line 2 = %v, want a refusal that names the line", err)
	}

	ctx := testwait.Context(t)
	conn := connect(t, ctx, testpg.URL(t))
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return Exec(ctx, tx, marked, nil) }); err == nil || !strings.Contains(err.Error(), "several trips") {
		t.Errorf("Exec of a marked migration = %v, want a refusal", err)
	}
	for name, migration := range map[string]Migration{
		"non-transactional": {Name: "0001_first.up.sql", NonTransactional: true},
		"baseline":          {Name: "0001_first.up.sql", Baseline: &Baseline{}},
		"statement timeout": {Name: "0001_first.up.sql", StatementTimeout: time.Minute},
		"lock_timeout":      {Name: "0001_first.up.sql", SQL: "SET LOCAL Lock_Timeout = '1min'; select 1"},
		"statement_timeout": {Name: "0001_first.up.sql", SQL: "select set_config('statement_timeout', '0', true)"},
		"with commit":       {Name: "0001_first.up.sql", SQL: "select 1; COMMIT; select 2"},
		"with reset":        {Name: "0001_first.up.sql", SQL: "reset all"},
	} {
		if err := (Locking{}).ExecOneQuery(ctx, conn, oneQueryLock, oneQueryVersions, migration); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("ExecOneQuery of a migration that cannot be one query (%s) = %v, want a refusal that says why", name, err)
		}
	}
}
