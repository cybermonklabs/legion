package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const issuesOpenRoleMigration = "20261229080401_issues_open_role.up.sql"

// TestTheMigrationThatOpensIssuesHoldsNoReadBackForLong: the migration waits for a transaction that reads issues, and each
// later read waits behind it. The runner's own bound is an hour here, so only the migration's ends that wait.
func TestTheMigrationThatOpensIssuesHoldsNoReadBackForLong(t *testing.T) {
	t.Parallel()
	body, err := migrationFiles.ReadFile("migrations/" + issuesOpenRoleMigration)
	if err != nil {
		t.Fatal(err)
	}
	const bound = "set local lock_timeout = '3s';"
	if strings.Count(string(body), bound) != 1 {
		t.Fatalf("the migration does not bound its wait by %q", bound)
	}
	for _, c := range []struct {
		name, text, patience string
		heldBack             bool
	}{
		{"as shipped", string(body), "30s", false},
		{"control: without its bound", strings.Replace(string(body), bound, "", 1), "5s", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := readBesideWaitingMigration(t, c.text, c.patience, !c.heldBack)
			if heldBack := ReadSQLState(err).Is(pgerrcode.LockNotAvailable); heldBack != c.heldBack || err != nil && !heldBack {
				t.Errorf("a read that waits %s at most ends with %v, want it held back: %t", c.patience, err, c.heldBack)
			}
		})
	}
}

func readBesideWaitingMigration(t *testing.T, migration, patience string, givesUp bool) error {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	db := openEmptyTestStore(t)
	files := fstest.MapFS{"migrations/0001_issues.up.sql": {Data: []byte(`
		do $$ begin
			create role dispatch_open nologin noinherit nobypassrls;
		exception when duplicate_object or unique_violation then null;
		end $$;
		create table public.issues (key text primary key);
		insert into public.issues values ('kept');
		alter table public.issues enable row level security;`)}}
	if err := db.migrate(ctx, files); err != nil {
		t.Fatal(err)
	}
	reader, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback(context.Background())
	var key string
	if err := reader.QueryRow(ctx, `select key from public.issues`).Scan(&key); err != nil {
		t.Fatalf("hold a read of issues: %v", err)
	}
	files["migrations/"+issuesOpenRoleMigration] = &fstest.MapFile{Data: []byte(migration)}
	fake := underLocking(db, time.Hour)
	pause := fake.Now().Add(retryPause(1))
	migrated := make(chan error, 1)
	go func() { migrated <- db.migrate(ctx, files) }()
	testwait.UntilBeforeAnswer(t, "the migration to wait for the held read, or to have given up a try", "the migration", migrated, func() (bool, bool) {
		var waiting bool
		if err := db.Pool.QueryRow(ctx, `select exists (select from pg_locks
			where relation = 'public.issues'::regclass and mode = 'AccessExclusiveLock' and not granted
				and database = (select oid from pg_database where datname = current_database()))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		reached := waiting || slices.ContainsFunc(fake.Armed(), pause.Equal)
		return reached, reached
	})
	ended := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, patience); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select key from public.issues`).Scan(&key)
	})
	if givesUp {
		fake.AwaitArmedAt(t, "the runner's pause after the migration gave up its first try", pause)
	}
	if err := reader.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if givesUp {
		fake.Advance(retryPause(1))
	}
	if err := testwait.Receive(t, "the migration to apply after the reader ends", migrated); err != nil {
		t.Fatal(err)
	}
	contentWant(t, db, `select string_agg(polname, ',') from pg_policy where polrelid = 'public.issues'::regclass`, "dispatch_open_role")
	return ended
}

// TestARunThatStartsAgainTakesIssuesWithNoOtherTable: a run that fails leaves its first files applied, so the next one starts
// inside the release and makes the roles equal after each file. A run that waited for issues with other tables locked
// would meet a save that has read an issue and writes one of those tables, and PostgreSQL would end the save.
func TestARunThatStartsAgainTakesIssuesWithNoOtherTable(t *testing.T) {
	t.Parallel()
	for _, stopped := range []int{20261229080404, 20261229080406} {
		t.Run(fmt.Sprintf("after %d", stopped), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, migrationBefore(t, openRoleMigration))
			seedContentProjects(t, database)
			const failed = "the run fails here"
			failsAfterStopped := func() ([]pgmigrate.Migration, error) {
				set, err := EmbeddedMigrations()
				for index := range set {
					if set[index].Version > stopped {
						set[index].SQL = `do $$ begin raise exception '` + failed + `'; end $$`
					}
				}
				return set, err
			}
			last := migrationBefore(t, firstOlderUpkeepMigration)
			if err := database.migrateSet(ctx, failsAfterStopped, last); err == nil || !strings.Contains(err.Error(), failed) {
				t.Fatalf("the first run ended with %v, want it stopped after %d", err, stopped)
			}

			save, _ := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			for _, statement := range []string{`set local deadlock_timeout = '10ms'`, `select from public.issues where key = 'KEYCASE-1'`} {
				if _, err := save.Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			ran := make(chan error, 1)
			go func() { ran <- database.migrateSet(ctx, EmbeddedMigrations, last) }()
			var held []string
			testwait.Until(t, "the next run to wait for issues, or to end", func() (bool, bool) {
				waits, locked, err := waitForIssues(ctx, database)
				if err != nil {
					t.Fatal(err)
				}
				held = locked
				return waits, waits || len(ran) > 0
			})
			if len(held) != 0 {
				t.Errorf("the next run waits for issues and holds %d other tables against every read: %q", len(held), held)
			}
			if _, err := save.Exec(ctx, `insert into public.user_issue_state (login, issue_key) values ('carol', 'KEYCASE-1')`); err != nil {
				t.Errorf("the save that had read the issue ended with %v", err)
			} else if err := save.Commit(ctx); err != nil {
				t.Errorf("commit the save: %v", err)
			}
			_ = save.Rollback(ctx)
			if err := testwait.Receive(t, "the next run to end", ran); err != nil {
				t.Errorf("the next run ended with %v", err)
			}
		})
	}
}

// waitForIssues answers whether a session of database waits to lock issues in access exclusive mode, and which other tables
// that session holds so. pg_locks holds the locks of every database, and copies of one template give a table the same oid,
// so it reads those of database alone. It reads them once: each mention of pg_locks in a statement reads them afresh.
func waitForIssues(ctx context.Context, database *Store) (waits bool, held []string, err error) {
	err = database.Pool.QueryRow(ctx, `with locks as materialized (
			select pid, relation, mode, granted from pg_locks
			where locktype = 'relation' and database = (select oid from pg_database where datname = current_database())
		)
		select count(*) > 0, coalesce(array_agg(distinct other.relation::regclass::text) filter (where other.relation is not null), '{}')
		from locks waiting left join locks other on other.pid = waiting.pid and other.granted
			and other.mode = 'AccessExclusiveLock' and other.relation in (select oid from pg_class where relkind in ('r', 'p'))
		where waiting.relation = 'public.issues'::regclass and waiting.mode = 'AccessExclusiveLock' and not waiting.granted`).Scan(&waits, &held)
	return waits, held, err
}

// TestTheWaitForIssuesIsReadInItsOwnDatabase: two copies of one template give issues the same oid, so a session that waits
// for issues in one copy names by number the issues of the other too. The control reads the same wait in the copy where it
// is.
func TestTheWaitForIssuesIsReadInItsOwnDatabase(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	version := migrationBefore(t, openRoleMigration)
	own, other := openMigratedTestStore(t, version), openMigratedTestStore(t, version)
	var ownIssues, otherIssues uint32
	for _, each := range []struct {
		database *Store
		oid      *uint32
	}{{own, &ownIssues}, {other, &otherIssues}} {
		if err := each.database.Pool.QueryRow(ctx, `select 'public.issues'::regclass::oid`).Scan(each.oid); err != nil {
			t.Fatal(err)
		}
	}
	if ownIssues != otherIssues {
		t.Fatalf("the two copies give issues the oids %d and %d, so neither can name the other's", ownIssues, otherIssues)
	}
	reader, err := other.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Release()
	locker, err := other.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Release()
	for _, step := range []struct {
		conn      *pgxpool.Conn
		statement string
	}{
		{reader, `begin; select from public.issues`},
		{locker, `begin; set local statement_timeout = 0; lock table public.projects in access exclusive mode`},
	} {
		if _, err := step.conn.Exec(ctx, step.statement); err != nil {
			t.Fatalf("%s: %v", step.statement, err)
		}
	}
	locked := make(chan error, 1)
	go func() {
		_, err := locker.Exec(ctx, `lock table public.issues in access exclusive mode`)
		locked <- err
	}()
	testwait.Until(t, "the session in the other copy to wait for issues", func() (bool, bool) {
		waits, _, err := waitForIssues(ctx, other)
		if err != nil {
			t.Fatal(err)
		}
		return waits, waits
	})
	if waits, held, err := waitForIssues(ctx, own); err != nil || waits || len(held) > 0 {
		t.Errorf("in the copy where nobody waits, a session waits for issues: %v, holding %q (%v); want none", waits, held, err)
	}
	if waits, held, err := waitForIssues(ctx, other); err != nil || !waits || !slices.Equal(held, []string{"projects"}) {
		t.Errorf("control: in the copy where it waits, a session waits for issues: %v, holding %q (%v); want it, holding projects", waits, held, err)
	}
	if _, err := reader.Exec(ctx, `rollback`); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the session in the other copy to lock issues", locked); err != nil {
		t.Fatal(err)
	}
	if _, err := locker.Exec(ctx, `rollback`); err != nil {
		t.Fatal(err)
	}
}
