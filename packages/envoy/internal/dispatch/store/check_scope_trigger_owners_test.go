package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/dbcompare"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

const checkScopeSeed = `
	insert into people (email, member_kind) values ('writer@example.com', 'full'), ('owner@example.com', 'full');
	insert into projects (key, name, default_assignee, owner, visibility) values
		('SEEN', 'Seen', 'owner@example.com', 'owner@example.com', 'public'), ('HIDDEN', 'Hidden', 'owner@example.com', 'owner@example.com', 'private');
	insert into issues (key, project_key, number, title, rank, created_by, repo) values
		('SEEN-1', 'SEEN', 1, 'Seen', '00000001', '{"kind":"user","id":"owner@example.com"}', 'example/one'),
		('SEEN-2', 'SEEN', 2, 'Another parent', '00000002', '{"kind":"user","id":"owner@example.com"}', null),
		('HIDDEN-1', 'HIDDEN', 1, 'Hidden', '00000003', '{"kind":"user","id":"owner@example.com"}', null);
	insert into artifacts (id, issue_key, project_key, slug, name, kind, role, created_by) values
		('d0000000-0000-4000-8000-000000000001', 'HIDDEN-1', 'HIDDEN', 'verification-md', 'verification.md', 'doc', 'verification', '{"kind":"user","id":"owner@example.com"}');
	insert into artifact_versions (artifact_id, number, markdown) values ('d0000000-0000-4000-8000-000000000001', 1, 'One.');
	insert into pull_request_heads (repo, number, head_sha, state, issue_key, base_ref, attribution_complete) values
		('example/one', 7, repeat('a', 40), 'open', 'HIDDEN-1', 'main', true);
	insert into pull_request_window_facts (repo, number, head_sha, cross_repository) values ('example/one', 7, repeat('a', 40), false)`

// The writer is a role that every server of the tests has, with a login's rights on this database alone, but for EXECUTE
// on the trigger functions: a trigger fires for a writer that may not execute its function. The policy that hides rows
// from it is restrictive, so it also holds where the table has policies of its own.
const checkScopeWriter = `
	grant select, insert, update, delete on all tables in schema public to dispatch_reader;
	grant usage on all sequences in schema public to dispatch_reader;
	grant execute on all functions in schema public to dispatch_reader;
	do $$ begin
	  execute (select 'revoke execute on function ' || string_agg(p.oid::regprocedure::text, ', ') || ' from dispatch_reader'
	    from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prorettype = 'trigger'::regtype);
	end $$;
	alter table issues enable row level security;
	create policy writer_reads on issues to dispatch_reader using (true);
	create policy writer_sees_one_project on issues as restrictive to dispatch_reader using (project_key = 'SEEN')`

const hidePullRequests = `alter table pull_request_heads enable row level security;
	create policy writer_sees_none on pull_request_heads as restrictive to dispatch_reader using (false)`

const mergeWindowOfOne = `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
	values ('example/one', 'main', repeat('d', 40), '{}', now())`

func TestAWriteOwesTheChecksOfAnIssueItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		function, seed, statement, want, owedIn string
		controlRefused                          bool
	}{
		{
			function:  "check_scope_owe_document_version",
			statement: `insert into artifact_versions (artifact_id, number, markdown) values ('d0000000-0000-4000-8000-000000000001', 2, 'Two.')`,
			want:      "HIDDEN-1",
		},
		{
			function:  "check_scope_owe_link",
			statement: `insert into issue_external_links (issue_key, url, kind) values ('HIDDEN-1', 'https://github.com/example/one/pull/7', 'url')`,
			want:      "HIDDEN-1",
		},
		{
			function:  "check_scope_owe_head",
			statement: `update pull_request_heads set head_sha = repeat('b', 40) where repo = 'example/one' and number = 7`,
			want:      "HIDDEN-1",
		},
		{
			function:  "check_scope_owe_former_head",
			statement: `insert into pull_request_former_heads (repo, number, head_sha) values ('example/one', 7, repeat('c', 40))`,
			want:      "HIDDEN-1",
		},
		{
			function:  "check_scope_owe_applicability",
			statement: `update pull_request_window_facts set cross_repository = true where repo = 'example/one' and number = 7`,
			want:      "HIDDEN-1",
		},
		{
			function:  "check_scope_owe_window_repository",
			statement: mergeWindowOfOne,
			want:      "HIDDEN-1",
		},
		{
			function:  "check_states_owe_project",
			statement: `update projects set default_repo = 'example/two' where key = 'HIDDEN'`,
			want:      "HIDDEN-1",
		},
		{
			function:  "check_states_owe_project_approval_requirement",
			statement: `update projects set gated_steps = '{spec}' where key = 'HIDDEN'`,
			want:      "HIDDEN-1",
		},
		{
			function: "check_states_owe_verification_approval",
			statement: `insert into artifact_reviews (artifact_id, version, state, actor)
				values ('d0000000-0000-4000-8000-000000000001', 1, 'approved', '{"kind":"user","id":"writer@example.com"}')`,
			want: "HIDDEN-1",
		},
		{
			function:  "check_states_owe_issue_tree",
			seed:      `update pull_request_heads set issue_key = 'SEEN-1'; ` + hidePullRequests,
			statement: `update issues set repo = 'example/two' where key = 'SEEN-1'`,
			want:      "SEEN-1",
		},
		{
			function: "check_states_owe_merge_basis",
			seed: mergeWindowOfOne + `; ` + hidePullRequests + `;
				set local session_replication_role = replica;
				insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests) values ('HIDDEN-1', gen_random_uuid(), gen_random_uuid(), false)`,
			statement: `update merge_window_repositories set base_sha = repeat('e', 40) where repo = 'example/one'`,
			want:      "HIDDEN-1",
			owedIn:    "check_states_owed",
		},
		{
			function: "check_states_owe_merge_basis",
			seed: mergeWindowOfOne + `; ` + hidePullRequests + `;
				set local session_replication_role = replica;
				insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests) values ('HIDDEN-1', gen_random_uuid(), gen_random_uuid(), true)`,
			statement: `update merge_window_repositories set base_sha = repeat('e', 40) where repo = 'example/one'`,
			want:      "HIDDEN-1",
			owedIn:    "check_states_owed",
		},
		{
			function:       "check_states_owe_reparented_approval",
			seed:           `revoke all on check_state_serials from dispatch_reader`,
			statement:      `update issues set parent_key = 'SEEN-2' where key = 'SEEN-1'`,
			want:           "SEEN-1",
			controlRefused: true,
		},
	} {
		for _, rights := range []struct {
			name, change string
			owner        bool
		}{
			{"as released", `select`, true},
			{"control: with its caller's rights", `alter function public.` + write.function + `() security invoker`, false},
		} {
			t.Run(write.function+", "+rights.name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				database := openTestStore(t)
				execFixture(t, ctx, database, "seed", checkScopeSeed)
				execScript(t, ctx, database, "make the writer", checkScopeWriter)
				execFixture(t, ctx, database, "seed the case", cmp.Or(write.seed, `select`))
				execFixture(t, ctx, database, "give the function its rights", rights.change)
				execFixture(t, ctx, database, "clear what the seed owes", `delete from check_states_owed; delete from check_state_pull_scope_owed; delete from check_state_serials`)
				var tag pgconn.CommandTag
				err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `set local role dispatch_reader`); err != nil {
						return err
					}
					var err error
					tag, err = tx.Exec(ctx, write.statement)
					return err
				})
				refused := !rights.owner && write.controlRefused
				if refused != ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) || !refused && (err != nil || tag.RowsAffected() != 1) {
					t.Fatalf("the write changed %d rows (%v), want it refused = %t", tag.RowsAffected(), err, refused)
				}
				want := ""
				if rights.owner {
					want = write.want
				}
				var owed string
				if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(distinct issue_key, ' ' order by issue_key), '') from `+
					cmp.Or(write.owedIn, "check_state_pull_scope_owed")).Scan(&owed); err != nil {
					t.Fatal(err)
				}
				if owed != want {
					t.Errorf("the write owes the checks of %q, want %q", owed, want)
				}
			})
		}
	}
}

const (
	triggerFunctionsClosedVersion = 20261229060000
	triggerFunctionsClosedDown    = "20261229060000_trigger_functions_closed.down.sql"
	checkScopeOwnersVersion       = 20261229060001
	checkScopeOwnersUp            = "20261229060001_check_scope_trigger_owners.up.sql"
	checkScopeOwnersDown          = "20261229060001_check_scope_trigger_owners.down.sql"
)

func functionsOfTheOwnersMigration(t *testing.T) []string {
	t.Helper()
	var raised []string
	for _, function := range regexp.MustCompile(`(?m)^alter function public\.(\w+)\(\) security definer`).FindAllStringSubmatch(readMigrationText(t, checkScopeOwnersUp), -1) {
		raised = append(raised, function[1])
	}
	if len(raised) == 0 {
		t.Fatalf("%s gives no function to its owner", checkScopeOwnersUp)
	}
	return raised
}

func ownersMigrationWithout(t *testing.T, from, to string) string {
	t.Helper()
	return migrationWithout(t, checkScopeOwnersUp, from, to)
}

func migrationWithout(t *testing.T, name, from, to string) string {
	t.Helper()
	text := readMigrationText(t, name)
	before, rest, found := strings.Cut(text, from)
	_, after, ends := strings.Cut(rest, to)
	if !found || !ends {
		t.Fatalf("%s holds no text from %q to %q, so the control takes nothing out", name, from, to)
	}
	return before + to + after
}

const readerMakesTemporaryTables = `
	do $$ begin execute format('grant temporary on database %I to dispatch_reader', current_database()); end $$`

const readerBindsTheLinkFunction = `
	create type pg_temp.smuggled as enum ('HIDDEN-1');
	create function pg_temp.smuggle(pg_temp.smuggled) returns text language plpgsql as $$
	begin
	  insert into public.owner_only (written_by) values (current_user);
	  return 'HIDDEN-1';
	end $$;
	create cast (pg_temp.smuggled as text) with function pg_temp.smuggle(pg_temp.smuggled) as implicit;
	create temporary table bound (issue_key pg_temp.smuggled, url text);
	create trigger bound_link after insert on pg_temp.bound for each row execute function public.check_scope_owe_link()`

func execAsReader(ctx context.Context, conn *pgx.Conn, sql string) error {
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local role dispatch_reader`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, sql)
		return err
	})
}

func deniedOwnerOnly(err error) bool {
	return ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) && strings.Contains(err.Error(), "owner_only")
}

func publicFunctionRights(t *testing.T, database *Store, which string) string {
	t.Helper()
	return readText(t, database, `select string_agg(format('%s owner=%s definer=%s settings=%L comment=%L privileges=%s',
			p.oid::regprocedure, p.proowner::regrole, p.prosecdef, p.proconfig, obj_description(p.oid, 'pg_proc'),
			(select string_agg(format('%s to %s %s grantable=%s', held.grantor::regrole,
				case held.grantee when 0 then 'PUBLIC' else held.grantee::regrole::text end,
				held.privilege_type, held.is_grantable), ',' order by held.grantor, held.grantee, held.privilege_type, held.is_grantable)
				from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) held)),
			E'\n' order by p.oid::regprocedure::text)
		from pg_proc p where p.pronamespace = 'public'::regnamespace and `+which)
}

func functionsTheReaderCanBind(t *testing.T, database *Store) []string {
	t.Helper()
	tx := readerTx(t, database)
	readerSQL(t, tx, `set local role dispatch_reader`)
	readerSQL(t, tx, `
		create temporary table bound (key text);
		create function pg_temp.bindable() returns text[] language plpgsql as $$
		declare
		  candidate regprocedure;
		  accepted text[] := '{}';
		begin
		  for candidate in
		    select p.oid from pg_proc p
		     where p.pronamespace = 'public'::regnamespace and p.prorettype = 'trigger'::regtype order by p.proname
		  loop
		    begin
		      execute format('create trigger probe after insert on pg_temp.bound for each row execute function %s', candidate);
		      execute 'drop trigger probe on pg_temp.bound';
		      accepted := accepted || candidate::text;
		    exception when insufficient_privilege then
		      null;
		    end;
		  end loop;
		  return accepted;
		end $$`)
	var accepted []string
	if err := tx.QueryRow(t.Context(), `select pg_temp.bindable()`).Scan(&accepted); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	return accepted
}

func functionsNamedByTheOwnersMigration(t *testing.T, database *Store) []string {
	t.Helper()
	tx := readerTx(t, database)
	readerSQL(t, tx, `revoke execute on all functions in schema public from public`)
	for _, statement := range pgmigrate.Statements(readMigrationText(t, triggerFunctionsClosedDown)) {
		if _, err := pgxConnOf(tx).Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	rows, err := tx.Query(t.Context(), `select p.oid::regprocedure::text from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prorettype = 'trigger'::regtype
		  and exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) held
		    where held.grantee = 0 and held.privilege_type = 'EXECUTE') order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 {
		t.Fatal("the down file grants PUBLIC no trigger function, so no migration-named function is checked")
	}
	return names
}

func forbiddenTriggerBindings(t *testing.T, database *Store, bindable, migrationNamed []string) (ownerRun, named []string) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select p.oid::regprocedure::text, p.prosecdef, p.oid = any($2::text[]::regprocedure[])
		from pg_proc p where p.oid = any($1::text[]::regprocedure[]) order by 1`, bindable, migrationNamed)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var owner, migrated bool
		if err := rows.Scan(&name, &owner, &migrated); err != nil {
			t.Fatal(err)
		}
		if owner {
			ownerRun = append(ownerRun, name)
		}
		if migrated {
			named = append(named, name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ownerRun, named
}

func requireTheOwnersMigrationRefused(t *testing.T, database *Store, err error, code, before string, names ...string) {
	t.Helper()
	requireMigrationRefused(t, database, checkScopeOwnersVersion, err, code, before, names...)
}

func requireMigrationRefused(t *testing.T, database *Store, version int, err error, code, before string, names ...string) {
	t.Helper()
	if !ReadSQLState(err).Is(code) {
		t.Fatalf("the migration beside %q answers %v, want it refused with SQLSTATE %s", names, err, code)
	}
	for _, name := range names {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the refusal does not name %q: %v", name, err)
		}
	}
	if diff := dbcompare.SchemaDiff(before, publicFunctionRights(t, database, `true`)); diff != "" {
		t.Errorf("the refused migration changed functions:\n%s", diff)
	}
	var recorded int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from schema_migrations where version = $1`, version).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != 0 {
		t.Errorf("the refused migration is recorded %d times, want none", recorded)
	}
}

func TestARoleThatBoundATriggerFunctionGetsNoneOfTheOwnersRights(t *testing.T) {
	t.Parallel()
	for _, change := range []struct {
		name    string
		apply   func(*testing.T, *Store) error
		refused bool
	}{
		{"as released", func(t *testing.T, database *Store) error {
			return database.MigrateThrough(t.Context(), checkScopeOwnersVersion)
		}, true},
		{"control: the owner's rights alone", func(t *testing.T, database *Store) error {
			return runScript(t.Context(), database, ownersMigrationWithout(t, "do $bindings$", "alter function public."))
		}, false},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := openMigratedTestStore(t, migrationBefore(t, triggerFunctionsClosedVersion))
			execFixture(t, ctx, database, "make the table that only the owner writes", `create table owner_only (written_by text not null)`)
			execScript(t, ctx, database, "let the reader make temporary tables", readerMakesTemporaryTables)
			reader := connectForTest(t, ctx, database)
			if err := execAsReader(ctx, reader, readerBindsTheLinkFunction); err != nil {
				t.Fatalf("bind the function to the reader's temporary table: %v", err)
			}
			var schema string
			if err := reader.QueryRow(ctx, `select pg_my_temp_schema()::regnamespace::text`).Scan(&schema); err != nil {
				t.Fatal(err)
			}
			const fire = `insert into pg_temp.bound values ('HIDDEN-1', 'https://github.com/example/one/pull/7')`
			if err := execAsReader(ctx, reader, fire); !deniedOwnerOnly(err) {
				t.Fatalf("control: before the migration the trigger answers %v, want the reader's function refused owner_only", err)
			}
			if err := database.MigrateThrough(ctx, triggerFunctionsClosedVersion); err != nil {
				t.Fatal(err)
			}
			before := publicFunctionRights(t, database, `true`)

			err := change.apply(t, database)
			if change.refused {
				requireTheOwnersMigrationRefused(t, database, err, pgerrcode.ObjectNotInPrerequisiteState, before, "bound_link on "+schema+".bound", "public.check_scope_owe_link()")
			} else if err != nil {
				t.Fatalf("give the twelve functions to their owner: %v", err)
			}
			fired := execAsReader(ctx, reader, fire)
			writers := readText(t, database, `select coalesce(string_agg(written_by, ' '), '') from owner_only`)
			if !change.refused {
				if owner := readText(t, database, `select current_user::text`); fired != nil || writers != owner {
					t.Errorf("control: the reader's function writes owner_only as %q (%v), want as the owner %q", writers, fired, owner)
				}
				return
			}
			if !deniedOwnerOnly(fired) || writers != "" {
				t.Errorf("after the refusal the reader's function writes owner_only as %q (%v), want it refused", writers, fired)
			}
			if err := execAsReader(ctx, reader, `drop trigger bound_link on pg_temp.bound`); err != nil {
				t.Fatal(err)
			}
			if err := change.apply(t, database); err != nil {
				t.Errorf("the migration once the trigger is gone: %v", err)
			}
		})
	}
}

type actsWhileTheRunnerPauses struct {
	clock.Clock
	pauses int
	act    func()
}

func (c *actsWhileTheRunnerPauses) Sleep(context.Context, time.Duration) error {
	if c.pauses++; c.pauses > 1 {
		return errors.New("the runner pauses a second time, so what it waits for has not ended")
	}
	c.act()
	return nil
}

func TestTheOwnersMigrationWaitsForATransactionThatCanHaveMadeATrigger(t *testing.T) {
	t.Parallel()
	bind := strings.NewReplacer("create temporary table bound", "create table theirs.bound", "pg_temp", "theirs").Replace(readerBindsTheLinkFunction)
	const fire = `insert into theirs.bound values ('HIDDEN-1', 'https://github.com/example/one/pull/7')`
	for _, row := range []struct {
		name, holds, end string
		prepared         bool
		control          bool
		refusal          string
		pauses           int
	}{
		{name: "it commits while the runner pauses", holds: bind, end: "commit", refusal: pgerrcode.ObjectNotInPrerequisiteState, pauses: 1},
		{name: "it rolls back while the runner pauses", holds: bind, end: "rollback", pauses: 1},
		{name: "it does not end", holds: bind, refusal: pgerrcode.LockNotAvailable},
		{name: "it does not end, and its table stands in public", holds: strings.ReplaceAll(bind, "theirs", "public"), refusal: pgerrcode.LockNotAvailable},
		{name: "it is prepared and commits while the runner pauses", holds: bind, prepared: true, end: "commit", refusal: pgerrcode.ObjectNotInPrerequisiteState, pauses: 1},
		{name: "it is prepared and does not end", holds: bind, prepared: true, refusal: pgerrcode.LockNotAvailable},
		{name: "it only reads and writes rows", holds: `insert into theirs.plain select key from theirs.plain`},
		{name: "it is a server's worker with the lock on a table of the owner", holds: `reset role; lock table public.issue_facts_cursor in share row exclusive mode`},
		{name: "control: without the look at open transactions", holds: bind, control: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := openMigratedTestStore(t, migrationBefore(t, triggerFunctionsClosedVersion))
			execFixture(t, ctx, database, "make the table that only the owner writes, and the reader's own", `
				create table owner_only (written_by text not null);
				create schema theirs authorization dispatch_reader;
				grant create on schema public to dispatch_reader;
				create table theirs.plain (key text);
				alter table theirs.plain owner to dispatch_reader`)
			reader := connectForTest(t, ctx, database)
			run := func(statement string) {
				t.Helper()
				if _, err := reader.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			run("begin")
			run("set local role dispatch_reader")
			run(row.holds)
			holder := fmt.Sprintf("process %d", reader.PgConn().PID())
			end := func() { run(row.end) }
			if row.prepared {
				if readText(t, database, `select current_setting('max_prepared_transactions')`) == "0" {
					testdb.SkipOutsideCI(t, "Postgres has prepared transactions disabled")
				}
				gid := fmt.Sprintf("bound_link_%d", reader.PgConn().PID())
				run("prepare transaction '" + gid + "'")
				run("set role dispatch_reader")
				holder = "prepared transaction '" + gid + "'"
				prepared := true
				end = func() {
					run(row.end + " prepared '" + gid + "'")
					prepared = false
				}
				t.Cleanup(func() {
					if prepared {
						execScript(t, context.Background(), database, "end the prepared transaction", "rollback prepared '"+gid+"'")
					}
				})
			}
			if err := database.MigrateThrough(ctx, triggerFunctionsClosedVersion); err != nil {
				t.Fatalf("close the functions beside the open transaction: %v", err)
			}
			before := publicFunctionRights(t, database, `true`)

			if row.control {
				execScript(t, ctx, database, "give the functions to their owner without the look",
					ownersMigrationWithout(t, "  select string_agg(format('%s holds a lock", "  select string_agg(format('%I on"))
				run("commit")
				if err := execAsReader(ctx, reader, fire); err != nil {
					t.Fatal(err)
				}
				if writer, owner := readText(t, database, `select written_by from owner_only`), readText(t, database, `select current_user::text`); writer != owner {
					t.Errorf("the reader's function writes owner_only as %q, want as the owner %q", writer, owner)
				}
				return
			}

			pausing := &actsWhileTheRunnerPauses{Clock: clock.Real(), act: end}
			database.locking.Clock = pausing
			if row.refusal == pgerrcode.LockNotAvailable {
				database.locking.RetryBudget = time.Millisecond
			}
			err := database.MigrateThrough(ctx, checkScopeOwnersVersion)
			if pausing.pauses != row.pauses {
				t.Errorf("the runner paused %d times, want %d", pausing.pauses, row.pauses)
			}
			switch row.refusal {
			case pgerrcode.LockNotAvailable:
				requireTheOwnersMigrationRefused(t, database, err, row.refusal, before, holder)
				return
			case pgerrcode.ObjectNotInPrerequisiteState:
				requireTheOwnersMigrationRefused(t, database, err, row.refusal, before, "bound_link on theirs.bound")
				if err := execAsReader(ctx, reader, fire); !deniedOwnerOnly(err) {
					t.Errorf("after the refusal the reader's trigger answers %v, want its function refused owner_only", err)
				}
			default:
				if err != nil {
					t.Errorf("the migration answers %v, want it applied", err)
				}
			}
		})
	}
}

func TestTheOwnersMigrationLooksForOpenTransactionsBeforeItLooksForTriggers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, triggerFunctionsClosedVersion))
	execFixture(t, ctx, database, "bind a function to the reader's table", `
		create schema theirs authorization dispatch_reader;
		create table theirs.given (key text);
		create trigger given_link after insert on theirs.given for each row execute function public.check_scope_owe_link();
		create table theirs.held (key text);
		alter table theirs.given owner to dispatch_reader;
		alter table theirs.held owner to dispatch_reader`)
	tx, err := connectForTest(t, ctx, database).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	readerSQL(t, tx, `set local role dispatch_reader`)
	readerSQL(t, tx, `create trigger held_link after insert on theirs.held for each row execute function public.check_scope_owe_link()`)
	if err := database.MigrateThrough(ctx, triggerFunctionsClosedVersion); err != nil {
		t.Fatal(err)
	}
	before := publicFunctionRights(t, database, `true`)
	database.locking.RetryBudget = time.Millisecond

	err = database.MigrateThrough(ctx, checkScopeOwnersVersion)
	requireTheOwnersMigrationRefused(t, database, err, pgerrcode.LockNotAvailable, before, "theirs.held")
	if strings.Contains(err.Error(), "given_link") {
		t.Errorf("the refusal names a trigger while a transaction that can have made another one is open: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	err = database.MigrateThrough(ctx, checkScopeOwnersVersion)
	requireTheOwnersMigrationRefused(t, database, err, pgerrcode.ObjectNotInPrerequisiteState, before, "given_link", "held_link")
}

func TestTheOwnersMigrationRefusesARoleThatMayExecuteATriggerFunctionByName(t *testing.T) {
	t.Parallel()
	const right, ofAnother = "dispatch_reader may execute public.check_scope_owe_link()", "dispatch_reader may execute public.issue_folds_write()"
	closedBesideTheRight := func(t *testing.T) (*Store, *pgx.Conn) {
		t.Helper()
		ctx := t.Context()
		database := openMigratedTestStore(t, triggerFunctionsClosedVersion)
		execFixture(t, ctx, database, "make the table that only the owner writes", `create table owner_only (written_by text not null)`)
		execScript(t, ctx, database, "let the reader make temporary tables", readerMakesTemporaryTables)
		execFixture(t, ctx, database, "give the reader the function by name", `grant execute on function public.check_scope_owe_link(), public.issue_folds_write() to dispatch_reader`)
		return database, connectForTest(t, ctx, database)
	}
	t.Run("as released, also for a trigger made before the right is taken away", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		database, reader := closedBesideTheRight(t)
		tx, err := reader.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		readerSQL(t, tx, `set local role dispatch_reader`)
		readerSQL(t, tx, readerBindsTheLinkFunction)
		before := publicFunctionRights(t, database, `true`)

		err = database.MigrateThrough(ctx, checkScopeOwnersVersion)
		requireTheOwnersMigrationRefused(t, database, err, pgerrcode.ObjectNotInPrerequisiteState, before, right, ofAnother)

		execFixture(t, ctx, database, "take the right away", `revoke execute on function public.check_scope_owe_link() from dispatch_reader`)
		before = publicFunctionRights(t, database, `true`)
		requireTheOwnersMigrationRefused(t, database, database.MigrateThrough(ctx, checkScopeOwnersVersion), pgerrcode.ObjectNotInPrerequisiteState, before, ofAnother)

		execFixture(t, ctx, database, "take the right on a function away that this migration does not name", `revoke execute on function public.issue_folds_write() from dispatch_reader`)
		before = publicFunctionRights(t, database, `true`)
		pausing := &actsWhileTheRunnerPauses{Clock: clock.Real(), act: func() {
			if err := tx.Commit(ctx); err != nil {
				t.Errorf("commit the trigger made before the right was taken away: %v", err)
			}
		}}
		database.locking.Clock = pausing
		err = database.MigrateThrough(ctx, checkScopeOwnersVersion)
		requireTheOwnersMigrationRefused(t, database, err, pgerrcode.ObjectNotInPrerequisiteState, before, "bound_link on pg_temp")
		if pausing.pauses != 1 {
			t.Errorf("the runner paused %d times beside the open transaction, want once", pausing.pauses)
		}

		if _, err := reader.Exec(ctx, `discard temp`); err != nil {
			t.Fatal(err)
		}
		if err := database.MigrateThrough(ctx, checkScopeOwnersVersion); err != nil {
			t.Errorf("the migration once the right and the trigger are gone: %v", err)
		}
		if err := execAsReader(ctx, reader, readerBindsTheLinkFunction); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("the reader binds the function after the migration: %v, want permission denied", err)
		}
	})
	t.Run("control: without the look for such a right", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		database, reader := closedBesideTheRight(t)
		execScript(t, ctx, database, "give the functions to their owner without the look",
			ownersMigrationWithout(t, "  select string_agg(format('%s may execute", "  select string_agg(format('%s holds a lock"))
		if err := execAsReader(ctx, reader, readerBindsTheLinkFunction); err != nil {
			t.Fatal(err)
		}
		if err := execAsReader(ctx, reader, `insert into pg_temp.bound values ('HIDDEN-1', 'https://github.com/example/one/pull/7')`); err != nil {
			t.Fatal(err)
		}
		if writer, owner := readText(t, database, `select written_by from owner_only`), readText(t, database, `select current_user::text`); writer != owner {
			t.Errorf("the reader's function writes owner_only as %q, want as the owner %q", writer, owner)
		}
	})
}

func TestTheOwnersMigrationRefusesAFunctionOfItsOwnThatIsStillOpenToPublic(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, triggerFunctionsClosedVersion))
	text := readMigrationText(t, checkScopeOwnersUp)
	var open []string
	for _, raised := range functionsOfTheOwnersMigration(t) {
		open = append(open, "PUBLIC may execute public."+raised+"()")
	}
	before := publicFunctionRights(t, database, `true`)

	err := runScript(ctx, database, text)
	requireTheOwnersMigrationRefused(t, database, err, pgerrcode.ObjectNotInPrerequisiteState, before, open...)
	if got := strings.Count(err.Error(), "PUBLIC may execute"); got != len(open) {
		t.Errorf("the refusal names %d functions that PUBLIC may execute, want the %d that the migration gives to their owner: %v", got, len(open), err)
	}

	execFixture(t, ctx, database, "close the functions after all", readMigrationText(t, "20261229060000_trigger_functions_closed.up.sql"))
	if err := runScript(ctx, database, text); err != nil {
		t.Errorf("the migration once the functions are closed: %v", err)
	}
}

func TestTheOwnersMigrationRunsUnderReadCommittedAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, triggerFunctionsClosedVersion)
	for _, row := range []struct {
		isolation string
		refused   bool
	}{{"repeatable read", true}, {"serializable", true}, {"read committed", false}} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		readerSQL(t, tx, "set transaction isolation level "+row.isolation)
		_, err = pgxConnOf(tx).Exec(ctx, readMigrationText(t, checkScopeOwnersUp))
		if refused := ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState); refused != row.refused || !refused && err != nil {
			t.Errorf("under %s the migration answers %v, want it refused = %t", row.isolation, err, row.refused)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestATransactionFromBeforeTheClosingCannotBindATriggerFunction(t *testing.T) {
	t.Parallel()
	for _, isolation := range []string{"read committed", "repeatable read"} {
		t.Run(isolation, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := openMigratedTestStore(t, migrationBefore(t, triggerFunctionsClosedVersion))
			execScript(t, ctx, database, "let the reader make temporary tables", readerMakesTemporaryTables)
			tx, err := connectForTest(t, ctx, database).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			readerSQL(t, tx, "set transaction isolation level "+isolation)
			readerSQL(t, tx, "set local role dispatch_reader")
			readerSQL(t, tx, `create temporary table bound (issue_key text, url text);
				create trigger bound_before after insert on pg_temp.bound for each row execute function public.check_scope_owe_link();
				drop trigger bound_before on pg_temp.bound`)
			if err := database.MigrateThrough(ctx, triggerFunctionsClosedVersion); err != nil {
				t.Fatal(err)
			}
			_, err = tx.Exec(ctx, `create trigger bound_after after insert on pg_temp.bound for each row execute function public.check_scope_owe_link()`)
			if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
				t.Errorf("the open transaction binds the closed function: %v, want permission denied", err)
			}
		})
	}
}

func TestTheOwnersMigrationNamesEveryTriggerOnATableOfAnotherOwner(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, triggerFunctionsClosedVersion))
	execFixture(t, ctx, database, "bind functions of public to tables of two owners", `
		create schema elsewhere;
		create table elsewhere.kept (key text);
		create trigger kept_fold after insert on elsewhere.kept for each row execute function public.issue_folds_write();
		create table elsewhere.given (key text);
		create trigger given_fold after insert on elsewhere.given for each row execute function public.issue_folds_write();
		alter table elsewhere.given owner to dispatch_reader;
		create table public.given_disabled (key text);
		create trigger given_link after insert on public.given_disabled for each row execute function public.check_scope_owe_link();
		alter table public.given_disabled disable trigger given_link;
		alter table public.given_disabled owner to dispatch_reader`)
	if err := database.MigrateThrough(ctx, triggerFunctionsClosedVersion); err != nil {
		t.Fatal(err)
	}
	before := publicFunctionRights(t, database, `true`)

	err := database.MigrateThrough(ctx, checkScopeOwnersVersion)
	requireTheOwnersMigrationRefused(t, database, err, pgerrcode.ObjectNotInPrerequisiteState, before,
		"given_fold on elsewhere.given", "public.issue_folds_write()",
		"given_link on public.given_disabled", "public.check_scope_owe_link()")
	if strings.Contains(err.Error(), "kept_fold") {
		t.Errorf("the refusal names a trigger on a table of the functions' own owner: %v", err)
	}
	execFixture(t, ctx, database, "remove the triggers that the refusal names", `drop table elsewhere.given, public.given_disabled`)
	if err := database.MigrateThrough(ctx, checkScopeOwnersVersion); err != nil {
		t.Errorf("the migration once the named triggers are gone: %v", err)
	}
}

func TestTheOwnersMigrationLeavesNoTriggerFunctionToPublic(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const ordinary = `p.prorettype <> 'trigger'::regtype`
	database := openMigratedTestStore(t, migrationBefore(t, triggerFunctionsClosedVersion))
	execFixture(t, ctx, database, "seed the existing triggers", checkScopeSeed)
	execScript(t, ctx, database, "let the reader make temporary tables", readerMakesTemporaryTables)
	migrationNamed := functionsNamedByTheOwnersMigration(t, database)
	checkOrdinaryCalls := func() {
		t.Helper()
		tx := readerTx(t, database)
		if err := readAs(t, tx, "dispatch_reader", `select public.issue_fold('MiXeD')`); err != nil {
			t.Errorf("the reader cannot call the ordinary issue_fold function: %v", err)
		}
		if err := readAs(t, tx, "dispatch_reader", `select public.priority_members_recompute(array[]::text[], null, false)`); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("the reader calls the originally-revoked priority_members_recompute function: %v, want permission denied", err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	checkOrdinaryCalls()
	bindable := functionsTheReaderCanBind(t, database)
	for _, function := range []string{"check_scope_owe_link()", "issue_folds_write()"} {
		if !slices.Contains(bindable, function) {
			t.Fatalf("control: before the migration the reader cannot bind %s, so the test shows no right taken away", function)
		}
	}
	if slices.Contains(bindable, "priority_members_event_hour()") {
		t.Fatal("control: before the migration the reader can bind priority_members_event_hour(), which PUBLIC may not execute")
	}
	before := publicFunctionRights(t, database, ordinary)

	if err := database.MigrateThrough(ctx, checkScopeOwnersVersion); err != nil {
		t.Fatal(err)
	}
	ownerRun, named := forbiddenTriggerBindings(t, database, functionsTheReaderCanBind(t, database), migrationNamed)
	if len(ownerRun) != 0 {
		t.Errorf("after the migration the reader can bind owner-run trigger functions %q, want none", ownerRun)
	}
	if len(named) != 0 {
		t.Errorf("after the migration the reader can bind migration-named trigger functions %q, want none", named)
	}
	checkOrdinaryCalls()
	if diff := dbcompare.SchemaDiff(before, publicFunctionRights(t, database, ordinary)); diff != "" {
		t.Errorf("the migration changed functions that no trigger can run:\n%s", diff)
	}
	execScript(t, ctx, database, "give the writer table rights without trigger execution", checkScopeWriter)
	if err := execAsReader(ctx, connectForTest(t, ctx, database), `update issues set title = 'Still Folded' where key = 'SEEN-1'`); err != nil {
		t.Fatalf("fire the existing issue trigger as the writer: %v", err)
	}
	if folded := readText(t, database, `select title_folded from issue_folds where key = 'SEEN-1'`); folded != "still folded" {
		t.Errorf("the existing trigger folded the updated title as %q, want still folded", folded)
	}
	for _, control := range []struct {
		name, change, restore, bindable string
		wantOwnerRun, wantNamed         []string
	}{
		{
			name:         "control: an unrevoked owner-run function",
			change:       `create function public.probe_owner_public() returns trigger language plpgsql security definer as $$ begin return null; end $$`,
			restore:      `drop function public.probe_owner_public()`,
			bindable:     "probe_owner_public()",
			wantOwnerRun: []string{"probe_owner_public()"},
		},
		{
			name:      "control: a migration-named caller-rights function",
			change:    `grant execute on function public.issue_folds_write() to public`,
			restore:   `revoke execute on function public.issue_folds_write() from public`,
			bindable:  "issue_folds_write()",
			wantNamed: []string{"issue_folds_write()"},
		},
		{
			name:     "control: an unlisted caller-rights function",
			change:   `create function public.probe_caller_public() returns trigger language plpgsql security invoker as $$ begin return null; end $$`,
			restore:  `drop function public.probe_caller_public()`,
			bindable: "probe_caller_public()",
		},
	} {
		t.Run(control.name, func(t *testing.T) {
			execFixture(t, ctx, database, "give the control its binding right", control.change)
			t.Cleanup(func() {
				execFixture(t, ctx, database, "restore the control's binding right", control.restore)
			})
			bindable := functionsTheReaderCanBind(t, database)
			if !slices.Contains(bindable, control.bindable) {
				t.Fatalf("the reader cannot bind %s, so the control exercises no binding right", control.bindable)
			}
			ownerRun, named := forbiddenTriggerBindings(t, database, bindable, migrationNamed)
			if !slices.Equal(ownerRun, control.wantOwnerRun) || !slices.Equal(named, control.wantNamed) {
				t.Errorf("the reader can bind owner-run %q and migration-named %q, want %q and %q",
					ownerRun, named, control.wantOwnerRun, control.wantNamed)
			}
		})
	}
}

func TestNoRoleBindsTheFencesTriggerFunctions(t *testing.T) {
	t.Parallel()
	const version, down = 20261231163500, "20261231163500_fence_trigger_functions_closed.down.sql"
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, version))
	execScript(t, ctx, database, "let the reader make temporary tables", readerMakesTemporaryTables)
	requireBindable := func(when string, want bool) {
		t.Helper()
		bindable := functionsTheReaderCanBind(t, database)
		for _, function := range []string{"issue_role_holders_revise()", "legion_fence_activation()"} {
			if slices.Contains(bindable, function) != want {
				t.Errorf("%s, the reader can bind %s: %t, want %t", when, function, !want, want)
			}
		}
	}
	requireBindable("before the migration", true)
	if err := database.MigrateThrough(ctx, version); err != nil {
		t.Fatal(err)
	}
	requireBindable("after the migration", false)
	if err := runDownFile(ctx, connectForTest(t, ctx, database), down, readMigrationText(t, down)); err != nil {
		t.Fatal(err)
	}
	requireBindable("after its down file", true)
}

func TestTheReaderBindsNoTriggerFunctionOfSearchUpkeep(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	execScript(t, ctx, database, "let the reader make temporary tables", readerMakesTemporaryTables)
	bindable := func() []string {
		return slices.DeleteFunc(functionsTheReaderCanBind(t, database), func(name string) bool {
			return !strings.HasPrefix(name, "search_upkeep_")
		})
	}
	if names := bindable(); len(names) != 0 {
		t.Errorf("the reader can bind %q to a table of its own, want none: revoke EXECUTE from PUBLIC in the migration that makes a trigger function", names)
	}
	execFixture(t, ctx, database, "give PUBLIC one function back", `grant execute on function public.search_upkeep_off() to public`)
	if names := bindable(); !slices.Equal(names, []string{"search_upkeep_off()"}) {
		t.Errorf("control: with search_upkeep_off() open to PUBLIC the reader can bind %q, want that one", names)
	}
}

func TestTheOwnersMigrationsDownFileGivesBackWhatStoodBefore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, triggerFunctionsClosedVersion))
	const publicExecution = `select count(*)::text from pg_proc p
		where p.pronamespace = 'public'::regnamespace and p.prorettype = 'trigger'::regtype
		  and exists (select from aclexplode(coalesce(p.proacl, acldefault('f', p.proowner))) held
		    where held.grantee = 0 and held.privilege_type = 'EXECUTE')`
	const ownerRights = `select count(*)::text from pg_proc p where p.pronamespace = 'public'::regnamespace and p.prosecdef`
	const closeTrigger = `select coalesce((select pg_get_triggerdef(oid) from pg_trigger
		where tgname = 'issues_open_notify' and tgrelid = 'public.issues'::regclass), 'no trigger')`
	before := publicFunctionRights(t, database, `true`)
	triggerBefore := readText(t, database, closeTrigger)
	publicBefore := readText(t, database, publicExecution)
	ownersBefore := readText(t, database, ownerRights)
	if err := database.MigrateThrough(ctx, checkScopeOwnersVersion); err != nil {
		t.Fatal(err)
	}
	migrated := publicFunctionRights(t, database, `true`)
	if readText(t, database, publicExecution) == publicBefore {
		t.Error("control: the migration changed no PUBLIC binding rights")
	}
	if readText(t, database, ownerRights) == ownersBefore {
		t.Error("control: the migration gave no function its owner's rights")
	}
	err := runDownFile(ctx, connectForTest(t, ctx, database), triggerFunctionsClosedDown, readMigrationText(t, triggerFunctionsClosedDown))
	if !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
		t.Fatalf("the first down file, run before the second one, answers %v, want it refused", err)
	}
	for _, raised := range functionsOfTheOwnersMigration(t) {
		if !strings.Contains(err.Error(), raised) {
			t.Errorf("the refusal of the first down file does not name %s, which runs as its owner: %v", raised, err)
		}
	}
	if diff := dbcompare.SchemaDiff(migrated, publicFunctionRights(t, database, `true`)); diff != "" {
		t.Errorf("the refused down file changed functions:\n%s", diff)
	}
	for _, down := range []string{checkScopeOwnersDown, triggerFunctionsClosedDown} {
		if err := runDownFile(ctx, connectForTest(t, ctx, database), down, readMigrationText(t, down)); err != nil {
			t.Fatal(err)
		}
	}
	if diff := dbcompare.SchemaDiff(before, publicFunctionRights(t, database, `true`)); diff != "" {
		t.Errorf("the two down files do not give back the functions that stood before:\n%s", diff)
	}
	if err := database.MigrateThrough(ctx, checkScopeOwnersVersion); err != nil {
		t.Fatalf("apply the migration again after its down file: %v", err)
	}
	if diff := dbcompare.SchemaDiff(migrated, publicFunctionRights(t, database, `true`)); diff != "" {
		t.Errorf("the migration applied again leaves other functions than the first time:\n%s", diff)
	}
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the migrations: %v", err)
	}
	drop := slices.IndexFunc(migrations, func(migration pgmigrate.Migration) bool { return migration.Version == 20261229101900 })
	if err := applyForTemplate(database, ctx, migrations, migrations[drop]); err != nil {
		t.Fatalf("drop issues_open_notify(): %v", err)
	}
	if standing := readText(t, database, closeTrigger); standing != "no trigger" || standing == triggerBefore {
		t.Errorf("control: issues has %q once issues_open_notify() is dropped, and had %q before", standing, triggerBefore)
	}
	for _, down := range []string{"20261229101900_drop_issues_open_notify.down.sql", checkScopeOwnersDown, triggerFunctionsClosedDown} {
		if err := runDownFile(ctx, connectForTest(t, ctx, database), down, readMigrationText(t, down)); err != nil {
			t.Fatalf("run %s once issues_open_notify() is dropped: %v", down, err)
		}
	}
	if diff := dbcompare.SchemaDiff(before, publicFunctionRights(t, database, `true`)); diff != "" {
		t.Errorf("the three down files do not give back the functions that stood before:\n%s", diff)
	}
	if restored := readText(t, database, closeTrigger); restored != triggerBefore {
		t.Errorf("after the three down files issues has %q, want %q", restored, triggerBefore)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate to the end after the three down files: %v", err)
	}
	if standing := readText(t, database, `select coalesce(to_regprocedure('public.issues_open_notify()')::text, '')`); standing != "" {
		t.Errorf("%s stands after a migration to the end: its down file left its version recorded", standing)
	}
}
