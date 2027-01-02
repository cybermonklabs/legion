//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var errRolledBack = errors.New("rolled back")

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

const (
	equalRolesFunctionSQL = `select pg_get_functiondef('public.dispatch_equal_request_roles()'::regprocedure)`
	servedRule            = `false = any(array[public.dispatch_rule_is_false(p.polqual), public.dispatch_rule_is_false(p.polwithcheck)])`
)

const requestRoleStateSQL = `
	select 'relation ' || c.relname || ' ' || array(select held::text from unnest(c.relacl) held where held::text ~ '^dispatch_(app|open)=' order by 1)::text
	from pg_catalog.pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'S')
	union all
	select 'column ' || c.relname || '.' || a.attname || ' ' || array(select held::text from unnest(a.attacl) held where held::text ~ '^dispatch_(app|open)=' order by 1)::text
	from pg_catalog.pg_attribute a join pg_catalog.pg_class c on c.oid = a.attrelid
	where c.relnamespace = 'public'::regnamespace and a.attacl::text ~ '[{,]dispatch_(app|open)=' and not a.attisdropped
	union all
	select 'function ' || p.oid::regprocedure || ' ' || array(select held::text from unnest(p.proacl) held where held::text ~ '^dispatch_(app|open)=' order by 1)::text
	from pg_catalog.pg_proc p where p.pronamespace = 'public'::regnamespace
	union all
	select format('policy %s on %s for %s to %s using (%s) check (%s)', rule.polname, rule.polrelid::regclass, rule.polcmd,
		array(select role::regrole::text from unnest(rule.polroles) role order by 1), pg_get_expr(rule.polqual, rule.polrelid), pg_get_expr(rule.polwithcheck, rule.polrelid))
	from pg_catalog.pg_policy rule join pg_catalog.pg_class c on c.oid = rule.polrelid where c.relnamespace = 'public'::regnamespace`

const keepRolesApart = `create or replace function public.dispatch_equal_request_roles() returns void language sql as 'select'`

const roleFileParts = 6

// TestTheRolesOfARequestHaveTheSameRightsAfterEachMigration: a server of the release before may work as dispatch_open while
// the files of a later one run, so each file has to leave the roles equal. A new database makes them equal once, after its
// last file, so that has to leave the same rights. The files run in parts, each a test of its own, so that the shards share
// them: a part starts from a database that made the roles equal once, and has to end with the rights of the next one's start.
func TestTheRolesOfARequestHaveTheSameRightsAfterEachMigration(t *testing.T) {
	t.Parallel()
	requireEqualRolesAfterEachFile(t, 1)
}

func TestTheRolesOfARequestHaveTheSameRightsAfterEachMigrationPart2(t *testing.T) {
	t.Parallel()
	requireEqualRolesAfterEachFile(t, 2)
}

func TestTheRolesOfARequestHaveTheSameRightsAfterEachMigrationPart3(t *testing.T) {
	t.Parallel()
	requireEqualRolesAfterEachFile(t, 3)
}

func TestTheRolesOfARequestHaveTheSameRightsAfterEachMigrationPart4(t *testing.T) {
	t.Parallel()
	requireEqualRolesAfterEachFile(t, 4)
}

func TestTheRolesOfARequestHaveTheSameRightsAfterEachMigrationPart5(t *testing.T) {
	t.Parallel()
	requireEqualRolesAfterEachFile(t, 5)
}

func TestTheRolesOfARequestHaveTheSameRightsAfterEachMigrationPart6(t *testing.T) {
	t.Parallel()
	requireEqualRolesAfterEachFile(t, roleFileParts)
}

func requireEqualRolesAfterEachFile(t *testing.T, part int) {
	t.Helper()
	before := migrationBefore(t, openRoleMigration)
	migrations := shippedMigrations(t)
	files := migrations[slices.IndexFunc(migrations, func(migration pgmigrate.Migration) bool { return migration.Version > before }):]
	from, to := len(files)*(part-1)/roleFileParts, len(files)*part/roleFileParts
	equalOnceAfter := func(count int) *Store {
		t.Helper()
		database := openMigratedTestStore(t, before)
		if count == 0 {
			return database
		}
		if _, err := database.applyPending(t.Context(), migrations, pgmigratetest.Through(migrations, files[count-1].Version)); err != nil {
			t.Fatal(err)
		}
		return database
	}
	database := equalOnceAfter(from)
	if _, err := database.prepareVersionTable(t.Context(), migrations); err != nil {
		t.Fatal(err)
	}
	for _, migration := range files[from:to] {
		if err := database.applyMigration(t.Context(), migrations, migration); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
		if differences := readNames(t, database.Pool, roleDifferencesSQL); len(differences) != 0 {
			t.Fatalf("after %s: %s", migration.Name, strings.Join(differences, "; "))
		}
	}
	var once *Store
	if part == roleFileParts {
		once = openTestStore(t)
	} else {
		once = equalOnceAfter(to)
	}
	if found := roleStateDifferences(readNames(t, once.Pool, requestRoleStateSQL), readNames(t, database.Pool, requestRoleStateSQL)); len(found) != 0 {
		t.Errorf("after %s: %d differences:\n%s", files[to-1].Name, len(found), strings.Join(found, "\n"))
	}
}

func TestTheComparisonsOfTheRequestRolesSeeADifference(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	makesEqual := readNames(t, database.Pool, equalRolesFunctionSQL)[0]
	changeRow(t, database, keepRolesApart)
	if err := applyLaterFile(t, database, "20991231000001_later_right", `revoke insert on public.comments from dispatch_app`); err != nil {
		t.Fatal(err)
	}
	if len(readNames(t, database.Pool, roleDifferencesSQL)) == 0 {
		t.Error("the roles stay equal without the function that makes them so, so the comparison sees nothing")
	}
	apart := readNames(t, database.Pool, requestRoleStateSQL)
	changeRow(t, database, makesEqual)
	changeRow(t, database, `select public.dispatch_equal_request_roles()`)
	if len(roleStateDifferences(readNames(t, database.Pool, requestRoleStateSQL), apart)) == 0 {
		t.Error("the rights are the same without the call, so the comparison of two databases sees nothing")
	}
}

func roleStateDifferences(once, each []string) (found []string) {
	for _, state := range once {
		if _, held := slices.BinarySearch(each, state); !held {
			found = append(found, "only after one call: "+state)
		}
	}
	for _, state := range each {
		if _, held := slices.BinarySearch(once, state); !held {
			found = append(found, "only after a call for each file: "+state)
		}
	}
	return found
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

// TestARightOnAClosedTableOpensItForNobody: the false policy of a closed table reaches dispatch_app alone, so a right that
// a migration gives by mistake must not reach dispatch_open.
func TestARightOnAClosedTableOpensItForNobody(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('ALPHA', 'alpha', 'carol@example.com')`)
	const mistake = `grant select on public.row_security_switch to dispatch_app`
	rowsOf := func(table, before string) (rows int, err error) {
		t.Helper()
		err = pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), before+`; set local role `+OpenRole); err != nil {
				return err
			}
			if err := tx.QueryRow(t.Context(), `select count(*) from public.`+table).Scan(&rows); err != nil {
				return err
			}
			return errRolledBack
		})
		return rows, err
	}

	changeRow(t, database, `grant select on public.row_security_switch to dispatch_open;
		create policy dispatch_open_role on public.row_security_switch to dispatch_open using (true) with check (true)`)
	if rows, err := rowsOf("row_security_switch", `select`); !errors.Is(err, errRolledBack) || rows != 1 {
		t.Fatalf("control: with a policy of its own dispatch_open reads %d rows of the closed table (%v), want 1", rows, err)
	}
	if err := applyLaterFile(t, database, "20991231000001_later_right", mistake); err != nil {
		t.Fatalf("the right on a closed table stops the run: %v", err)
	}
	if rows, err := rowsOf("row_security_switch", `select`); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Errorf("after the run dispatch_open reads %d rows of the closed table (%v), want SQLSTATE 42501", rows, err)
	}
	contentWant(t, database, `select count(*)::text from pg_policy where polrelid = 'public.row_security_switch'::regclass and polname = 'dispatch_open_role'`, "0")
	if rows, err := rowsOf("projects", `select`); !errors.Is(err, errRolledBack) || rows == 0 {
		t.Errorf("after the run dispatch_open reads %d projects (%v), want each of them", rows, err)
	}

	definition := readNames(t, database.Pool, equalRolesFunctionSQL)[0]
	if strings.Count(definition, servedRule) != 1 {
		t.Fatal("control: the function does not hold the condition that the test takes out")
	}
	everyTable := strings.Replace(definition, servedRule, "true", 1)
	if rows, err := rowsOf("row_security_switch", everyTable+`; select public.dispatch_equal_request_roles()`); !errors.Is(err, errRolledBack) || rows != 1 {
		t.Errorf("control: without the condition dispatch_open reads %d rows of the closed table (%v), want 1", rows, err)
	}
}

// TestTheOpenRoleReadsNoTableThatShowsARequestNoRow: a policy that shows every row to dispatch_open is right only where a
// request reads through a rule of its own.
func TestTheOpenRoleReadsNoTableThatShowsARequestNoRow(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const table = `create table public.%[1]s (id integer); insert into public.%[1]s values (1); alter table public.%[1]s enable row level security; `
	cases := []struct {
		table, policies string
		rows            int
	}{
		{"later_unruled", ``, 0},
		{"later_closed", `create policy closed on public.%[1]s to dispatch_app using (false) with check (false)`, 0},
		{"later_closed_twice", `create policy reads on public.%[1]s for select to dispatch_app using (false);
			create policy writes on public.%[1]s for insert to dispatch_app with check (false)`, 0},
		{"later_closed_to_all", `create policy closed on public.%[1]s using (false)`, 0},
		{"later_without_rule", `create policy empty on public.%[1]s for select to dispatch_app`, 0},
		{"later_served", `create policy reads on public.%[1]s for select to dispatch_app using (true)`, 1},
	}
	var file strings.Builder
	for _, c := range cases {
		file.WriteString(fmt.Sprintf(table, c.table))
		if c.policies != "" {
			file.WriteString(fmt.Sprintf(c.policies, c.table) + ";")
		}
	}
	if err := applyLaterFile(t, database, "20991231000001_later_tables", file.String()); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		for _, role := range []string{RequestRole, OpenRole} {
			var rows int
			err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(t.Context(), `set local role `+role); err != nil {
					return err
				}
				return tx.QueryRow(t.Context(), `select count(*) from public.`+c.table).Scan(&rows)
			})
			if err != nil && !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Fatal(err)
			}
			if rows != c.rows {
				t.Errorf("%s reads %d rows of %s, want %d", role, rows, c.table, c.rows)
			}
		}
	}
	const kept = `select count(*)::text from pg_catalog.pg_policy where polname = 'dispatch_open_role' and polrelid = 'elsewhere.kept'::regclass`
	changeRow(t, database, `create schema elsewhere`)
	changeRow(t, database, `create table elsewhere.kept (id integer)`)
	changeRow(t, database, `create policy dispatch_open_role on elsewhere.kept using (true)`)
	changeRow(t, database, `select public.dispatch_equal_request_roles()`)
	contentWant(t, database, kept, "1")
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

func holdRowSecurityTables(t *testing.T, database *Store) pgx.Tx {
	t.Helper()
	tables := readNames(t, database.Pool, `select oid::regclass::text from pg_class where relrowsecurity and relnamespace = 'public'::regnamespace`)
	if len(tables) == 0 {
		t.Fatal("no table has row security, so nothing is held")
	}
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), `lock table `+strings.Join(tables, ", ")+` in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	return holder
}

// TestARunWithNothingToChangeWaitsForNoTable: each start of a server ends in such a run, also beside a table that somebody
// holds. The control reads the rules through pg_get_expr, which opens each table that has a policy.
func TestARunWithNothingToChangeWaitsForNoTable(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name, rule string
		waits      bool
	}{
		{name: "the rules as pg_policy stores them", rule: servedRule},
		{name: "control: the rules as pg_get_expr writes them", waits: true,
			rule: `'false' <> any(array[pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid)])`},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			changeRow(t, database, strings.Replace(readNames(t, database.Pool, equalRolesFunctionSQL)[0], servedRule, run.rule, 1))
			holdRowSecurityTables(t, database)
			database.locking.Timeout, database.locking.RetryBudget = shortLockTimeout, time.Nanosecond
			err := database.Migrate(t.Context())
			if waited := ReadSQLState(err).Is(pgerrcode.LockNotAvailable); waited != run.waits || err != nil && !waited {
				t.Errorf("the run beside the held tables ends with %v, want a lock timeout: %t", err, run.waits)
			}
		})
	}
}

// TestTheRunnerWaitsForATableThatNeedsThePolicyOfTheOpenRole: a policy is made under a lock on its table, so a holder that
// ends between two attempts must not end the run, neither at its end nor in the transaction of a migration.
func TestTheRunnerWaitsForATableThatNeedsThePolicyOfTheOpenRole(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(*testing.T, *Store) error{
		"at the end of a run": func(_ *testing.T, database *Store) error { return database.Migrate(context.Background()) },
		"with a migration that takes a right": func(t *testing.T, database *Store) error {
			return applyLaterFile(t, database, "20991231000001_later_right", `revoke insert on public.comments from dispatch_app`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			changeRow(t, database, `drop policy dispatch_open_role on public.issues`)
			holder := holdRowSecurityTables(t, database)
			fake := underLocking(database, shortLockTimeout)
			pause := fake.Now().Add(retryPause(1))
			ended := make(chan error, 1)
			go func() { ended <- run(t, database) }()
			testwait.UntilBeforeAnswer(t, "the runner's pause after its first attempt", "the run", ended, func() (bool, bool) {
				paused := slices.ContainsFunc(fake.Armed(), pause.Equal)
				return paused, paused
			})
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			fake.Advance(retryPause(1))
			if err := testwait.Receive(t, "the run to end once the table is free", ended); err != nil {
				t.Fatalf("the run once the table is free: %v", err)
			}
			contentWant(t, database, `select count(*)::text from pg_policy where polrelid = 'public.issues'::regclass and polname = 'dispatch_open_role'`, "1")
			if differences := readNames(t, database.Pool, roleDifferencesSQL); len(differences) != 0 {
				t.Errorf("after the run: %s", strings.Join(differences, "; "))
			}
		})
	}
}

// TestARuleThatIsFalseIsKnownWithoutItsTable compares the stored form with what pg_get_expr writes, for each policy of the
// schema and for rules of other forms.
func TestARuleThatIsFalseIsKnownWithoutItsTable(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `create table public.later_rules (id integer);
		create policy never on public.later_rules using (false) with check (false);
		create policy never_by_cast on public.later_rules using ('f'::boolean);
		create policy always on public.later_rules using (true) with check (true);
		create policy never_in_brackets on public.later_rules using ((false));
		create policy never_true on public.later_rules using (1 = 2) with check (not true);
		create policy never_with_more on public.later_rules using (false and id = 1);
		create policy writes on public.later_rules for insert with check (id = 1)`)
	const counts = `select count(*) filter (where known) || ' false, ' || count(*) filter (where not known) || ' other, ' || count(*) filter (where known is distinct from written) || ' wrong'
		from pg_policy p cross join lateral (values
			(dispatch_rule_is_false(p.polqual), pg_get_expr(p.polqual, p.polrelid) = 'false'),
			(dispatch_rule_is_false(p.polwithcheck), pg_get_expr(p.polwithcheck, p.polrelid) = 'false')) rule(known, written)`
	contentWant(t, database, counts+` where p.polrelid = 'public.later_rules'::regclass`, "4 false, 6 other, 0 wrong")
	contentWant(t, database, `select split_part(held, ', ', 3) from (`+counts+`) every(held)`, "0 wrong")
}
