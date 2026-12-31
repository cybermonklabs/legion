package store

import (
	"io/fs"
	"path"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/internal/functionlist"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/internal/sqlclass"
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

func TestTheBookkeepingRulesNameEachTriggerTheyRefuse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                      string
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
			name: "a trigger whose function writes a bookkeeping table and another one",
			apply: `create table fixture_keys (key text);
				create function fixture_note_key() returns trigger language plpgsql as $$
				begin
					update request_keys set owner = owner where login = new.login and idempotency_key = new.idempotency_key;
					insert into fixture_keys values (new.idempotency_key);
					return new;
				end $$;
				create trigger fixture_note_key after insert on request_key_steps
				for each row execute function fixture_note_key()`,
			migration: "same",
			trigger:   "fixture_note_key",
		},
		{
			name: "request_keys_wire_answer's function redefined by an execute, which the migrations' text does not show",
			apply: `create table fixture_answers (key text);
				do $do$ begin
					execute $create$create or replace function request_keys_wire_answer() returns trigger language plpgsql as $$
						begin insert into fixture_answers values (new.idempotency_key); return new; end $$$create$;
				end $do$`,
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

// databaseFunctions gives the class of each function of public as db holds it, whoever made it. A function that writes
// bookkeeping tables alone keeps the class Bookkeeping.
func databaseFunctions(t *testing.T, db *Store) map[string]sqlclass.Class {
	t.Helper()
	var definitions string
	if err := db.Pool.QueryRow(t.Context(), `
		select string_agg(pg_get_functiondef(oid), E';\n' order by oid) from pg_proc
		where pronamespace = 'public'::regnamespace and prokind in ('f', 'p')
		  and not exists (select from pg_depend where classid = 'pg_proc'::regclass and objid = pg_proc.oid and deptype = 'e')`).Scan(&definitions); err != nil {
		t.Fatal(err)
	}
	classes, err := functionlist.ReadExact(fstest.MapFS{"database/1_functions.up.sql": {Data: []byte(definitions + ";\n")}}, "database")
	if err != nil {
		t.Fatal(err)
	}
	return classes
}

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

func bookkeepingTableOffences(t *testing.T, db *Store, defined map[string]sqlclass.Class) []string {
	t.Helper()
	tables, functions := sqlclass.BookkeepingTables(), databaseFunctions(t, db)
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
			if _, held := defined[*row.Function]; held && functions[*row.Function] != sqlclass.Write {
				continue
			}
		}
		offences = append(offences, row.Offence)
	}
	return offences
}
