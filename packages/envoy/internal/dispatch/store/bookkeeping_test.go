package store

import (
	"io/fs"
	"path"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/functionlist"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/sqlclass"
)

func TestTheBookkeepingTablesKeepTheirRules(t *testing.T) {
	t.Parallel()
	db := openMigratedTestStore(t, latestVersion)
	tables := sqlclass.BookkeepingTables()
	var n int
	if err := db.Pool.QueryRow(t.Context(), `
		select count(*) from pg_class
		where relnamespace = 'public'::regnamespace and relname = any($1) and relkind in ('r', 'p')`,
		tables[:]).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != len(tables) {
		t.Fatalf("migrated database holds %d of the bookkeeping tables %q", n, tables)
	}
	for _, offence := range bookkeepingTableOffences(t, db, migrationFunctions(t, "")) {
		t.Error(offence)
	}
}

// Each fixture breaks the trigger rule in one way, and the rules name the trigger it leaves.
func TestTheBookkeepingRulesNameEachTriggerTheyRefuse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// apply is the fixture's SQL, and migration the part of it a later migration defines,
		// which the function inventory reads beside the shipped migrations.
		apply, migration, trigger string
	}{
		{
			name: "a trigger whose function writes another table",
			apply: `create table fixture_keys (key text);
				create function fixture_copy_key() returns trigger language plpgsql as $$
				begin insert into fixture_keys values (new.idempotency_key); return new; end $$;
				create trigger fixture_copy_key before insert on request_keys
				for each row execute function fixture_copy_key()`,
			migration: "same",
			trigger:   "fixture_copy_key",
		},
		{
			name: "a trigger on a function no migration defines",
			apply: `create function fixture_unlisted() returns trigger language plpgsql as $$
				begin return new; end $$;
				create trigger fixture_unlisted before insert on request_keys
				for each row execute function fixture_unlisted()`,
			trigger: "fixture_unlisted",
		},
		{
			name: "request_keys_wire_answer's function redefined to write another table",
			apply: `create table fixture_answers (key text);
				create or replace function request_keys_wire_answer() returns trigger language plpgsql as $$
				begin insert into fixture_answers values (new.idempotency_key); return new; end $$`,
			migration: "same",
			trigger:   "request_keys_wire_answer",
		},
		{
			name: "request_keys_wire_answer re-created on a function no migration defines",
			apply: `create function fixture_unlisted_answer() returns trigger language plpgsql as $$
				begin return new; end $$;
				drop trigger request_keys_wire_answer on request_keys;
				create trigger request_keys_wire_answer before insert or update on request_keys
				for each row execute function fixture_unlisted_answer()`,
			trigger: "request_keys_wire_answer",
		},
		{
			name: "a trigger on another schema's function named like a migration function",
			apply: `create schema fixture;
				create table fixture.answers (key text);
				create function fixture.request_keys_wire_answer() returns trigger language plpgsql as $$
				begin insert into fixture.answers values (new.idempotency_key); return new; end $$;
				create trigger fixture_other_schema before insert on request_keys
				for each row execute function fixture.request_keys_wire_answer()`,
			trigger: "fixture_other_schema",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := openMigratedTestStore(t, latestVersion)
			if _, err := db.Pool.Exec(t.Context(), tc.apply); err != nil {
				t.Fatalf("apply the fixture: %v", err)
			}
			migration := ""
			if tc.migration == "same" {
				migration = tc.apply
			}
			offences := bookkeepingTableOffences(t, db, migrationFunctions(t, migration))
			if len(offences) != 1 || !strings.Contains(offences[0], "has trigger "+tc.trigger+" ") {
				t.Fatalf("offences %q, want one naming trigger %s", offences, tc.trigger)
			}
		})
	}
}

// migrationFunctions is the function inventory of the shipped migrations, followed by a later
// migration holding fixture when it is not empty.
func migrationFunctions(t *testing.T, fixture string) map[string]sqlclass.Class {
	t.Helper()
	files := fstest.MapFS{}
	if err := fs.WalkDir(migrationFiles, "migrations", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(migrationFiles, name)
		files[name] = &fstest.MapFile{Data: data}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if fixture != "" {
		files[path.Join("migrations", "99999999999999_bookkeeping_fixture.up.sql")] = &fstest.MapFile{Data: []byte(fixture)}
	}
	classes, err := functionlist.Read(files, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	return classes
}

// bookkeepingTableOffences reads db's catalog for what would let a write confined to the bookkeeping
// tables change another table: a trigger whose function functions does not hold (a built-in, an
// extension's or another schema's counts as writing, since the migrations define functions in
// public) or gives as writing, and a foreign key from another table that writes rows on update or
// delete. A trigger whose function functions holds as Read or Lock, such as a BEFORE trigger that
// sets the columns of its own row, is allowed.
func bookkeepingTableOffences(t *testing.T, db *Store, functions map[string]sqlclass.Class) []string {
	t.Helper()
	tables := sqlclass.BookkeepingTables()
	rows, err := db.Pool.Query(t.Context(), `
		select format('%s has trigger %I running %s', tgrelid::regclass, tgname, tgfoid::regproc),
		       case when pronamespace = 'public'::regnamespace then proname end
		from pg_trigger
		join pg_class on pg_class.oid = tgrelid
		join pg_proc on pg_proc.oid = tgfoid
		where not tgisinternal and relnamespace = 'public'::regnamespace and relname = any($1)
		union all
		select format('%s has a foreign key %I from %s which writes rows on update or delete',
		              confrelid::regclass, conname, conrelid::regclass), null
		from pg_constraint
		join pg_class as referenced on referenced.oid = confrelid
		join pg_class as referencing on referencing.oid = conrelid
		where contype = 'f' and referenced.relnamespace = 'public'::regnamespace
		  and referenced.relname = any($1)
		  and (confdeltype in ('c', 'n', 'd') or confupdtype in ('c', 'n', 'd'))
		  and (referencing.relnamespace <> 'public'::regnamespace or referencing.relname <> all($1))
		order by 1`, tables[:])
	if err != nil {
		t.Fatal(err)
	}
	type rule struct {
		Offence  string
		Function *string
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[rule])
	if err != nil {
		t.Fatal(err)
	}
	var offences []string
	for _, row := range found {
		if row.Function != nil {
			if class, held := functions[*row.Function]; held && class != sqlclass.Write {
				continue
			}
		}
		offences = append(offences, row.Offence)
	}
	return offences
}
