package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// roleDifferencesSQL compares what the two roles of a request may do, however each came to it, and the rights that a new
// object gives them. offset 0 keeps has_sequence_privilege from a relation that is no sequence.
const roleDifferencesSQL = `
	select 'dispatch_open is a member of dispatch_app' where pg_has_role('dispatch_open', 'dispatch_app', 'MEMBER')
	union all
	select 'the roles differ on ' || held.object || '/' || held.privilege from (
		select c.relname::text, privilege, has_table_privilege('dispatch_app', c.oid, privilege), has_table_privilege('dispatch_open', c.oid, privilege)
		from pg_catalog.pg_class c cross join unnest(array['SELECT', 'INSERT', 'UPDATE', 'DELETE', 'TRUNCATE', 'REFERENCES', 'TRIGGER', 'MAINTAIN']) privilege
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm')
		union all
		select c.relname::text, privilege, has_sequence_privilege('dispatch_app', c.oid, privilege), has_sequence_privilege('dispatch_open', c.oid, privilege)
		from pg_catalog.pg_class c cross join unnest(array['USAGE', 'SELECT', 'UPDATE']) privilege
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'S'
		union all
		select c.relname || '.' || a.attname, privilege, has_column_privilege('dispatch_app', c.oid, a.attnum, privilege), has_column_privilege('dispatch_open', c.oid, a.attnum, privilege)
		from pg_catalog.pg_attribute a join pg_catalog.pg_class c on c.oid = a.attrelid
		cross join unnest(array['SELECT', 'INSERT', 'UPDATE', 'REFERENCES']) privilege
		where c.relnamespace = 'public'::regnamespace and a.attacl is not null and not a.attisdropped
		union all
		select p.oid::regprocedure::text, 'EXECUTE', has_function_privilege('dispatch_app', p.oid, 'EXECUTE'), has_function_privilege('dispatch_open', p.oid, 'EXECUTE')
		from pg_catalog.pg_proc p where p.pronamespace = 'public'::regnamespace
		union all
		select 'schema public', privilege, has_schema_privilege('dispatch_app', 'public', privilege), has_schema_privilege('dispatch_open', 'public', privilege)
		from unnest(array['USAGE', 'CREATE']) privilege
		offset 0
	) held(object, privilege, request, open) where held.request <> held.open
	union all
	select 'the default rights differ on ' || case made.defaclobjtype when 'r' then 'tables' when 'S' then 'sequences' else made.defaclobjtype::text end
	from pg_catalog.pg_default_acl made
	where array(select acl.privilege_type from aclexplode(made.defaclacl) acl where acl.grantee = 'dispatch_app'::regrole order by 1)
		<> array(select acl.privilege_type from aclexplode(made.defaclacl) acl where acl.grantee = 'dispatch_open'::regrole order by 1)`

const openRoleMigration = 20261225163006

// keepRolesApart takes the work from the function that makes the rights equal, so that a run goes on without it.
const keepRolesApart = `create or replace function public.dispatch_equal_request_roles() returns void language sql as 'select'`

// TestTheRolesOfARequestHaveTheSameRightsAfterEachMigration: a server of the release before works as dispatch_open while
// the files of a later one run, so each file has to leave the roles equal.
func TestTheRolesOfARequestHaveTheSameRightsAfterEachMigration(t *testing.T) {
	t.Parallel()
	firstDifference := func(t *testing.T, change string) (file string, differences []string) {
		t.Helper()
		before := migrationBefore(t, openRoleMigration)
		database := openMigratedTestStore(t, before)
		migrations := shippedMigrations(t)
		if _, err := database.prepareVersionTable(t.Context(), migrations); err != nil {
			t.Fatal(err)
		}
		for _, migration := range migrations {
			if migration.Version <= before {
				continue
			}
			if err := database.applyMigration(t.Context(), migrations, migration); err != nil {
				t.Fatalf("apply %s: %v", migration.Name, err)
			}
			if differences := readNames(t, database.Pool, roleDifferencesSQL); len(differences) != 0 {
				return migration.Name, differences
			}
			if migration.Version == openRoleMigration && change != "" {
				changeRow(t, database, change)
			}
		}
		return "", nil
	}
	t.Run("as the runner applies them", func(t *testing.T) {
		t.Parallel()
		if file, differences := firstDifference(t, ""); file != "" {
			t.Errorf("after %s: %s", file, strings.Join(differences, "; "))
		}
	})
	t.Run("control: nothing makes the rights equal", func(t *testing.T) {
		t.Parallel()
		if file, _ := firstDifference(t, keepRolesApart); file == "" {
			t.Error("the roles stay equal without the function that makes them so, so the comparison sees nothing")
		}
	})
}

// TestAPartitionThatAServerMakesHasTheSameRightsForBothRoles: a server makes a partition long after the last run.
func TestAPartitionThatAServerMakesHasTheSameRightsForBothRoles(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	ensure(t, database, 603)
	if err := database.EnsureMeaningVectorPartitions(t.Context()); err != nil {
		t.Fatal(err)
	}
	made := append(readNames(t, database.Pool, `select public.meaning_vectors_partition_name(key) from projects where key = 'SEEDA'`), "text_trees_v603")
	closed := closedRelations(t, database.Pool)
	for _, name := range made {
		if !slices.Contains(closed, name) {
			t.Errorf("%s is not closed to requests as its table is", name)
		}
	}
	if faults := closedRelationFaults(t, database.Pool); len(faults) != 0 {
		t.Errorf("a request keeps %q", faults)
	}
	changeRow(t, database, `create table public.later_by_hand (id bigserial)`)
	if differences := readNames(t, database.Pool, roleDifferencesSQL); len(differences) != 0 {
		t.Errorf("after a server made partitions and a table: %s", strings.Join(differences, "; "))
	}
	changeRow(t, database, `grant select on public.text_trees_v603 to dispatch_open`)
	if got, want := readNames(t, database.Pool, roleDifferencesSQL), []string{"the roles differ on text_trees_v603/SELECT"}; !slices.Equal(got, want) {
		t.Errorf("control: with a right on one partition the comparison finds %q, want %q", got, want)
	}
}

func applyLaterFile(t *testing.T, database *Store, name, sql string) error {
	t.Helper()
	_, err := database.MigrateVersions(context.Background(), fstest.MapFS{name + ".up.sql": {Data: []byte(sql)}}, nil)
	return err
}

func TestALaterMigrationTakesARightFromBothRoles(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const mayWrite = `select has_table_privilege('dispatch_app', 'comments', 'INSERT') || ' ' || has_table_privilege('dispatch_open', 'comments', 'INSERT')`
	contentWant(t, database, mayWrite, "true true")
	if err := applyLaterFile(t, database, "20991231000001_later_right", `revoke insert on public.comments from dispatch_app`); err != nil {
		t.Fatal(err)
	}
	contentWant(t, database, mayWrite, "false false")
}

// TestAMigrationWhoseRightsCannotBeMadeEqualIsUndone: the runner makes the rights equal in the transaction of the file.
func TestAMigrationWhoseRightsCannotBeMadeEqualIsUndone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const name = "20991231000001_later_table"
	const table = `create table public.later_table (id integer); revoke delete on public.later_table from dispatch_app;`
	err := applyLaterFile(t, database, name, table+`
		create or replace function public.dispatch_equal_request_roles() returns void language plpgsql as $$ begin raise exception 'the rights stay apart'; end $$;`)
	if err == nil || !strings.Contains(err.Error(), "the rights stay apart") {
		t.Fatalf("the run returned %v, want the failure to make the rights equal", err)
	}
	const left = `select coalesce(to_regclass('public.later_table')::text, 'no table') || ', recorded ' || (select count(*) from schema_migrations where version = 20991231000001)`
	contentWant(t, database, left, "no table, recorded 0")
	if err := applyLaterFile(t, database, name, table); err != nil {
		t.Fatalf("the repaired file: %v", err)
	}
	contentWant(t, database, left, "later_table, recorded 1")
}

// TestARunNamesATableThatShowsTheOpenRoleNoRow: a request that works as dispatch_open would find such a table empty, and
// no error would say so.
func TestARunNamesATableThatShowsTheOpenRoleNoRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	err := applyLaterFile(t, database, "20991231000001_later_table", keepRolesApart+`;
		create table public.later_table (id integer); alter table public.later_table enable row level security;
		create policy later_rule on public.later_table to dispatch_app using (true);`)
	if err == nil || !strings.Contains(err.Error(), "a request may read later_table, and no policy there admits dispatch_open") {
		t.Errorf("the run returned %v, want an error that names later_table", err)
	}
}
