package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func requireBacklinkScopedPartsLocks(t *testing.T) {
	t.Helper()
	migrations := shippedMigrations(t)
	index := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool {
		return m.Name == "20261226000015_issue_backlink_scoped_parts.up.sql"
	})
	if index < 0 {
		t.Fatal("the shipped set lacks the scoped-parts migration")
	}
	migration := migrations[index]
	if migration.Version != backlinkCountLastVersion {
		t.Fatalf("the scoped-parts migration is version %d, want the lock matrix's last version %d", migration.Version, backlinkCountLastVersion)
	}

	t.Run("scoped-parts-locks-on-the-new-count-table", func(t *testing.T) {
		db := openMigratedTestStore(t, migrationBefore(t, migration.Version))
		rows, err := db.Pool.Query(t.Context(), `select relname from pg_class
			where relnamespace = 'public'::regnamespace and relkind in ('r', 'p')`)
		if err != nil {
			t.Fatal(err)
		}
		tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		want := map[string][]string{
			"issue_backlink_count_claims": {"RowShareLock"},
			"issue_backlink_counts":       {"AccessExclusiveLock", "ShareUpdateExclusiveLock"},
		}
		got := map[string][]string{}
		for _, lock := range migrationLocks(t, db, migration) {
			t.Logf("%s: %s", migration.Name, lock)
			if !slices.Contains(tables, lock.name) || lock.mode == "AccessShareLock" {
				continue
			}
			got[lock.name] = append(got[lock.name], lock.mode)
		}
		for table, modes := range got {
			if !slices.Equal(modes, want[table]) {
				t.Errorf("the scoped-parts migration's locks on %s = %v, want %v", table, modes, want[table])
			}
		}
		for table, modes := range want {
			if !slices.Equal(got[table], modes) {
				t.Errorf("the scoped-parts migration's locks on %s = %v, want %v", table, got[table], modes)
			}
		}
	})

	for _, held := range []struct {
		name, mode, waiting string
		statements          []string
		firstLock           bool
	}{
		{name: "preexisting-counted-readers", mode: "AccessShareLock"},
		{name: "preexisting-counted-writers", mode: "RowExclusiveLock"},
		{name: "stored-count-reader", mode: "AccessShareLock", waiting: "AccessExclusiveLock",
			statements: []string{`select from public.issue_backlink_counts limit 0`}},
		{name: "stored-count-writer", mode: "RowExclusiveLock", waiting: "AccessExclusiveLock",
			statements: []string{`update public.issue_backlink_counts set count = count + 1 where issue_key = 'BCLOCK-1'`}},
		{name: "first-lock-before-the-file-timeout", mode: "ShareUpdateExclusiveLock", waiting: "ShareUpdateExclusiveLock", firstLock: true,
			statements: []string{`lock table public.issue_backlink_counts in share update exclusive mode`}},
	} {
		t.Run("scoped-parts-"+held.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			db := openMigratedTestStore(t, migrationBefore(t, migration.Version))
			if _, err := db.Pool.Exec(ctx, `insert into public.issue_backlink_counts
				(issue_key, definition_id, part, count, counted_at, first_counted_at, generation)
				values ('BCLOCK-1', 'lock-test', '', 1, now(), now(), 1)`); err != nil {
				t.Fatal(err)
			}
			if held.mode == "RowExclusiveLock" && held.waiting == "" {
				if err := commitLockOrderStatements(ctx, db, backlinkLockOrderSeed(40)); err != nil {
					t.Fatalf("seed the counted writers: %v", err)
				}
			}
			recordBacklinkScopedDDL(t, db)
			conn, holder := openWriteTx(t, ctx, db, held.name)
			defer func() { _ = holder.Rollback(context.Background()) }()
			tables := []string{"issue_backlink_counts"}
			statements := held.statements
			if held.waiting == "" {
				tables = backlinkCountRelationOrder(t)
				for _, table := range tables {
					if held.mode == "RowExclusiveLock" {
						statements = append(statements, backlinkCountWriteOf(table, 1).statement.sql)
					} else {
						statements = append(statements, "select from public."+pgx.Identifier{table}.Sanitize()+" limit 0")
					}
				}
			}
			for _, statement := range statements {
				if _, err := holder.Exec(ctx, statement); err != nil {
					t.Fatalf("hold %s: %v", held.name, err)
				}
			}
			for _, table := range tables {
				var granted bool
				if err := db.Pool.QueryRow(ctx, `select exists (select from pg_locks
					where pid = $1 and relation = $2::regclass and mode = $3 and granted)`,
					conn.PgConn().PID(), "public."+table, held.mode).Scan(&granted); err != nil || !granted {
					t.Fatalf("%s holds %s on %s: granted=%t, err=%v", held.name, held.mode, table, granted, err)
				}
			}

			runner, pid := singleConnection(t, db)
			if held.waiting != "" {
				runCtx, cancel := context.WithCancel(ctx)
				returned := make(chan error, 1)
				exited := make(chan struct{})
				go func() {
					defer close(exited)
					_, err := runner.applyMigrationOnce(runCtx, runner.locking, migrations, migration)
					returned <- err
				}()
				defer func() {
					cancel()
					<-exited
				}()
				var began time.Time
				var firstLockGranted bool
				testwait.Until(t, "the scoped-parts runner to wait for "+held.waiting+" behind "+held.name, func() (bool, bool) {
					err := db.Pool.QueryRow(ctx, `select w.waitstart,
						exists (select from pg_locks h where h.pid = w.pid and h.relation = w.relation
							and h.mode = 'ShareUpdateExclusiveLock' and h.granted)
						from pg_locks w where w.pid = $1
							and w.relation = 'public.issue_backlink_counts'::regclass
							and w.mode = $2 and not w.granted and w.waitstart is not null
							and $3 = any(pg_blocking_pids(w.pid))`,
						pid, held.waiting, int32(conn.PgConn().PID())).Scan(&began, &firstLockGranted)
					if err == nil {
						return true, true
					}
					if !errors.Is(err, pgx.ErrNoRows) {
						t.Fatalf("read the scoped-parts runner's lock wait: %v", err)
					}
					select {
					case err := <-returned:
						t.Fatalf("the scoped-parts runner returned before pg_locks showed its wait behind %s: %v", held.name, err)
					default:
					}
					return false, false
				})
				if firstLockGranted == held.firstLock {
					t.Errorf("runner first lock granted=%t, want %t", firstLockGranted, !held.firstLock)
				}
				err := testwait.Receive(t, "the scoped-parts attempt to time out behind "+held.name, returned)
				var timeout *pgmigrate.LockTimeoutError
				if !errors.As(err, &timeout) || !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || timeout.FirstLock != held.firstLock {
					t.Fatalf("the scoped-parts attempt returned %v, want a lock timeout with FirstLock=%t", err, held.firstLock)
				}
				bound := 500 * time.Millisecond
				if held.firstLock {
					bound = pgmigrate.FirstLockTimeout
					if timeout.Timeout != bound {
						t.Errorf("the pre-file first-lock timeout = %v, want %v, not the file's 500ms", timeout.Timeout, bound)
					}
				}
				if elapsed := waitedSince(t, db, began); elapsed < bound {
					t.Errorf("the %s wait returned after %s from its observed start, before %s", held.waiting, elapsed, bound)
				} else {
					t.Logf("%s: %s returned %s after its observed wait began, configured bound %s, first lock %t", held.name, held.waiting, elapsed, bound, held.firstLock)
				}
				requireBacklinkScopedAttemptRolledBack(t, db, migration)
				if err := holder.Rollback(ctx); err != nil {
					t.Fatalf("release %s: %v", held.name, err)
				}
			}
			if ran, err := runner.applyMigrationOnce(ctx, runner.locking, migrations, migration); err != nil || !ran {
				t.Fatalf("apply the scoped-parts migration after %s: ran=%t, err=%v", held.name, ran, err)
			}
			requireBacklinkScopedDDLApplied(t, db, migration)
		})
	}
}

func recordBacklinkScopedDDL(t *testing.T, db *Store) {
	t.Helper()
	if _, err := db.Pool.Exec(t.Context(), `
		create table backlink_scoped_ddl_seen (position bigint generated always as identity, tag text not null);
		create function record_backlink_scoped_ddl() returns event_trigger language plpgsql as $$
		begin
			if current_setting('lock_timeout') <> '500ms' then
				raise exception 'scoped-parts DDL lock_timeout is %, want 500ms', current_setting('lock_timeout');
			end if;
			insert into backlink_scoped_ddl_seen (tag) values (tg_tag);
		end $$;
		create event trigger record_backlink_scoped_ddl on ddl_command_start
			when tag in ('ALTER TABLE', 'CREATE FUNCTION') execute function record_backlink_scoped_ddl();
	`); err != nil {
		t.Fatalf("install the scoped-parts DDL observer: %v", err)
	}
}

func requireBacklinkScopedAttemptRolledBack(t *testing.T, db *Store, migration pgmigrate.Migration) {
	t.Helper()
	var recorded, newKeys, newReady, validated bool
	var statements int
	if err := db.Pool.QueryRow(t.Context(), `select
		exists (select from schema_migrations where version = $1),
		to_regprocedure('public.issue_backlink_count_keys_da99a6d8d40c(jsonb)') is not null,
		to_regprocedure('public.issue_backlink_fill_ready(text,text[])') is not null,
		(select convalidated from pg_constraint where conrelid = 'public.issue_backlink_counts'::regclass
			and conname = 'issue_backlink_counts_part_check'),
		(select count(*)::int from backlink_scoped_ddl_seen)`, migration.Version).Scan(&recorded, &newKeys, &newReady, &validated, &statements); err != nil {
		t.Fatal(err)
	}
	if recorded || newKeys || newReady || !validated || statements != 0 {
		t.Errorf("the timed-out attempt left changes: recorded=%t, keys=%t, ready=%t, original check validated=%t, DDL records=%d",
			recorded, newKeys, newReady, validated, statements)
	}
}

func requireBacklinkScopedDDLApplied(t *testing.T, db *Store, migration pgmigrate.Migration) {
	t.Helper()
	ctx := t.Context()
	rows, err := db.Pool.Query(ctx, `select tag from backlink_scoped_ddl_seen order by position`)
	if err != nil {
		t.Fatal(err)
	}
	tags, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ALTER TABLE", "CREATE FUNCTION", "CREATE FUNCTION"}; !slices.Equal(tags, want) {
		t.Errorf("the runner executed DDL %v, want %v, each under 500ms lock_timeout", tags, want)
	}
	var recorded, validated, ready bool
	var scoped, unscoped int
	if err := db.Pool.QueryRow(ctx, `select
		exists (select from schema_migrations where version = $1),
		(select convalidated from pg_constraint where conrelid = 'public.issue_backlink_counts'::regclass
			and conname = 'issue_backlink_counts_part_check'),
		cardinality(array_remove(public.issue_backlink_count_keys_da99a6d8d40c('{"author":{"kind":"user","id":"alice"},"person_scope":true}'), null)),
		cardinality(array_remove(public.issue_backlink_count_keys_da99a6d8d40c('{"author":{"kind":"user","id":"alice"}}'), null)),
		public.issue_backlink_fill_ready('lock-test', array['missing-issue'])`, migration.Version).Scan(&recorded, &validated, &scoped, &unscoped, &ready); err != nil {
		t.Fatalf("use both scoped-parts helper functions: %v", err)
	}
	if !recorded || validated || scoped != 4 || unscoped != 3 || !ready {
		t.Errorf("scoped-parts result: recorded=%t, check validated=%t, scoped keys=%d, unscoped keys=%d, missing issue ready=%t",
			recorded, validated, scoped, unscoped, ready)
	}
	for _, part := range []string{"scoped-author:alice", "not-a-part"} {
		_, err := db.Pool.Exec(ctx, `insert into public.issue_backlink_counts
			(issue_key, definition_id, part, count, counted_at, first_counted_at, generation)
			values ('BCLOCK-2', 'lock-test', $1, 1, now(), now(), 1)`, part)
		if part == "scoped-author:alice" {
			if err != nil {
				t.Errorf("store the expanded part: %v", err)
			}
		} else if state := ReadSQLState(err); !state.Is(pgerrcode.CheckViolation) || state.PgError().ConstraintName != "issue_backlink_counts_part_check" {
			t.Errorf("store invalid part %q: %v, want issue_backlink_counts_part_check", part, err)
		}
	}
	t.Logf("%s recorded after all three DDL statements and both helper calls", migration.Name)
}
