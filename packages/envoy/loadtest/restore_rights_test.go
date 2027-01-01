package main

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const rightsInDatabaseSQL = `with named(what, rights) as (
	select 'schema ' || nspname, coalesce(nspacl, acldefault('n', nspowner)) from pg_namespace where nspname = 'public'
	union all
	select 'relation ' || oid::regclass, coalesce(relacl, acldefault(case relkind when 'S' then 's'::"char" else 'r'::"char" end, relowner))
	  from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p', 'v', 'm', 'S')
	union all
	select 'column ' || attrelid::regclass || '.' || attname, attacl
	  from pg_attribute join pg_class on pg_class.oid = attrelid where relnamespace = 'public'::regnamespace and attacl is not null
	union all
	select 'function ' || p.oid::regprocedure, coalesce(proacl, acldefault('f', proowner)) from pg_proc p
	 where pronamespace = 'public'::regnamespace and not exists (select from pg_depend d where d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e')
	union all
	select 'default ' || defaclobjtype::text || ' ' || coalesce(nullif(defaclnamespace, 0)::regnamespace::text, 'everywhere'), defaclacl from pg_default_acl
)
select what || ': ' || privilege_type || ' to ' || case grantee when 0 then 'everybody' else grantee::regrole::text end
  from named, aclexplode(rights) order by 1`

func rightsInDatabase(t *testing.T, conn *pgx.Conn) []string {
	t.Helper()
	rows, err := conn.Query(context.Background(), rightsInDatabaseSQL)
	if err != nil {
		t.Fatal(err)
	}
	rights, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return rights
}

func splitReaderRights(rights []string) (others, reader []string) {
	for _, right := range rights {
		if strings.HasSuffix(right, " to dispatch_reader") {
			reader = append(reader, right)
		} else {
			others = append(others, right)
		}
	}
	return others, reader
}

func rightsConn(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func TestARestoredDumpHasTheRightsThatItsMigrationsGaveAndTook(t *testing.T) {
	t.Parallel()
	_, source := openRestoreTestSource(t)
	dir := filepath.Join(t.TempDir(), "dump")
	if err := runDump([]string{"-dsn-file", dumpTestDSNFile(t, source), "-out", dir}); err != nil {
		t.Fatalf("loadgen dump: %v", err)
	}
	target := restoreTestTarget(t)
	if err := runRestore([]string{"-dsn-file", dumpTestDSNFile(t, target), "-dump", dir, "-dump-prefix", "dumps/test/"}); err != nil {
		t.Fatalf("loadgen restore: %v", err)
	}
	restored := rightsConn(t, target)
	want, _ := splitReaderRights(rightsInDatabase(t, rightsConn(t, source)))
	got, reader := splitReaderRights(rightsInDatabase(t, restored))
	lost := slices.DeleteFunc(slices.Clone(want), func(right string) bool { return slices.Contains(got, right) })
	added := slices.DeleteFunc(slices.Clone(got), func(right string) bool { return slices.Contains(want, right) })
	if len(lost) > 0 || len(added) > 0 {
		t.Errorf("of the source's %d rights the restored database lacks %d, and it has %d that the source does not:\nlacks %s\nhas %s",
			len(want), len(lost), len(added), strings.Join(lost[:min(len(lost), 20)], "\n      "), strings.Join(added[:min(len(added), 20)], "\n    "))
	}
	if len(reader) == 0 {
		t.Error("the restored database gives dispatch_reader no right, and the restore made that role before the rights")
	}
	for _, masked := range restoreMaskedColumns {
		if right := "column " + masked + ": SELECT to dispatch_reader"; slices.Contains(reader, right) {
			t.Errorf("the restored database has the right %s, a column that the dump masks", right)
		}
	}
	record, ok, err := readRestoreSource(context.Background(), restored)
	if err != nil || !ok || record.Rights == nil || record.Rights.Statements == 0 || len(record.Rights.UnknownFiles) > 0 {
		t.Errorf("the restore recorded the rights %+v (%t, %v), want the statements that it ran and no unknown file", record.Rights, ok, err)
	}
}

func TestTheRightsOfARestoredDumpAreGivenBackAgainWhereThatStepFailed(t *testing.T) {
	t.Parallel()
	_, source := openRestoreTestSource(t)
	dir := filepath.Join(t.TempDir(), "dump")
	if err := runDump([]string{"-dsn-file", dumpTestDSNFile(t, source), "-out", dir}); err != nil {
		t.Fatalf("loadgen dump: %v", err)
	}
	target := restoreTestTarget(t)
	conn := rightsConn(t, target)
	exec := func(sql string) {
		t.Helper()
		if _, err := conn.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`create schema closed`)
	exec(`create function closed.refuse() returns event_trigger language plpgsql as $$ begin raise exception 'no rights today'; end $$`)
	exec(`create event trigger refuse_rights on ddl_command_start when tag in ('ALTER DEFAULT PRIVILEGES') execute function closed.refuse()`)
	file := dumpTestDSNFile(t, target)
	err := runRestore([]string{"-dsn-file", file, "-dump", dir, "-dump-prefix", "dumps/test/"})
	if err == nil || !strings.Contains(err.Error(), "no rights today") || !strings.Contains(err.Error(), "-"+rightsOnlyFlag) {
		t.Fatalf("a restore whose rights the server refuses ended with %v, want the refusal and the flag that repeats the step", err)
	}
	if got, want := restoreTestTableDigests(t, target, false), restoreTestTableDigests(t, source, true); !maps.Equal(got, want) {
		t.Errorf("after the refusal the database holds %v, want the restored %v", got, want)
	}
	exec(`drop event trigger refuse_rights`)
	if err := runRestore([]string{"-dsn-file", file, "-" + rightsOnlyFlag}); err != nil {
		t.Fatalf("loadgen restore -%s: %v", rightsOnlyFlag, err)
	}
	got, _ := splitReaderRights(rightsInDatabase(t, conn))
	if want, _ := splitReaderRights(rightsInDatabase(t, rightsConn(t, source))); !slices.Equal(got, want) {
		t.Errorf("the repeated step left %d rights, want the source's %d", len(got), len(want))
	}
	if record, ok, err := readRestoreSource(context.Background(), conn); err != nil || !ok || record.Rights == nil {
		t.Errorf("the repeated step recorded %+v (%t, %v), want its rights", record.Rights, ok, err)
	}
}

func TestTheRightsComeFromTheAppliedMigrationsInTheirOrder(t *testing.T) {
	t.Parallel()
	migrations := []pgmigrate.Migration{
		{Version: 1, Name: "1_closed.up.sql", SQL: `create function public.f() returns int language sql as $$ select 1 $$;
revoke all on function public.f() from public;
-- grant execute on function public.f() to everybody_in_a_comment;
grant execute on function public.f() to dispatch_app;`},
		{Version: 2, Name: "2_plain.up.sql", SQL: `create table public.t (id int)`},
		{Version: 3, Name: "3_blocks.up.sql", SQL: `do $$ begin if exists (select from pg_roles where rolname = 'dispatch_reader') then grant select (id) on public.t to dispatch_reader; end if; end $$;
do $$ begin create role late nologin; grant late to current_user; end $$;`},
		{Version: 4, Name: "4_later.up.sql", SQL: `revoke all on public.t from dispatch_app`},
		{Version: 5, Name: "5_defaults.up.sql", SQL: `alter default privileges in schema public grant select on tables to dispatch_app; grant usage on schema public to dispatch_app`},
	}
	files, unknown := rightsOfMigrations(migrations, []int{1, 2, 3, 5, 9})
	var got []string
	for _, file := range files {
		for _, statement := range file.statements {
			got = append(got, file.name+": "+strings.Join(strings.Fields(statement)[:3], " "))
		}
	}
	want := []string{
		"1_closed.up.sql: revoke all on", "1_closed.up.sql: grant execute on",
		"3_blocks.up.sql: do $$ begin",
		"5_defaults.up.sql: alter default privileges", "5_defaults.up.sql: grant usage on",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the statements about rights are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !slices.Equal(unknown, []int{9}) {
		t.Errorf("the applied files that the program lacks are %v, want the one of version 9", unknown)
	}
}
