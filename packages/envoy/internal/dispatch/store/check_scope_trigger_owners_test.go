package store

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/dbcompare"
	"github.com/sjawhar/envoy/internal/pgmigrate"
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

// TestAWriteOwesTheChecksOfAnIssueItsWriterDoesNotSee writes as a role that sees the issues of SEEN alone, once for each
// trigger function. The control gives the function its caller's rights: then nothing is owed, and no error says so. The
// policy on issues hides nothing from the last three functions. So their cases hide the pull requests, or close the table
// that the function writes.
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
				execFixture(t, ctx, database, "make the writer", checkScopeWriter)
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
	checkScopeOwnersVersion = 20261229060000
	checkScopeOwnersDown    = "20261229060000_check_scope_trigger_owners.down.sql"
)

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

const triggerFunctionProbes = `
	create function public.probe_default() returns trigger language plpgsql as $$ begin return null; end $$;
	create function public.probe_granted() returns trigger language plpgsql
	  security definer set search_path = pg_catalog, public, pg_temp as $$ begin return null; end $$;
	revoke execute on function public.probe_granted() from public;
	grant execute on function public.probe_granted() to public;
	comment on function public.probe_granted() is 'What its maker''s comment said';
	create function public.probe_named() returns trigger language plpgsql as $$ begin return null; end $$;
	revoke execute on function public.probe_named() from public;
	grant execute on function public.probe_named() to dispatch_reader;
	create function public.probe_revoked() returns trigger language plpgsql as $$ begin return null; end $$;
	revoke execute on function public.probe_revoked() from public;
	create function public.probe_gone() returns trigger language plpgsql as $$ begin return null; end $$;
	create function public.probe_ordinary() returns integer language sql as $$ select 1 $$;
	create function public.probe_ordinary_granted() returns integer language sql as $$ select 1 $$;
	revoke execute on function public.probe_ordinary_granted() from public;
	grant execute on function public.probe_ordinary_granted() to public;
	create function public.probe_ordinary_revoked() returns integer language sql as $$ select 1 $$;
	revoke execute on function public.probe_ordinary_revoked() from public`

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
	return readText(t, database, `select string_agg(format('%s definer=%s settings=%s comment=%s execute=%s',
			p.oid::regprocedure, p.prosecdef, p.proconfig, obj_description(p.oid, 'pg_proc'),
			(select string_agg(case held.grantee when 0 then 'PUBLIC' else held.grantee::regrole::text end, ',' order by held.grantee)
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

func requireTheOwnersMigrationRefused(t *testing.T, database *Store, err error, before string, triggers ...string) {
	t.Helper()
	if !ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
		t.Fatalf("the migration beside %q answers %v, want it refused with SQLSTATE %s", triggers, err, pgerrcode.ObjectNotInPrerequisiteState)
	}
	for _, trigger := range triggers {
		if !strings.Contains(err.Error(), trigger) {
			t.Errorf("the refusal does not name %q: %v", trigger, err)
		}
	}
	if diff := dbcompare.SchemaDiff(before, publicFunctionRights(t, database, `true`)); diff != "" {
		t.Errorf("the refused migration changed functions:\n%s", diff)
	}
	if recorded := readText(t, database, `select count(*)::text from schema_migrations where version = 20261229060000`); recorded != "0" {
		t.Errorf("the refused migration is recorded %s times, want none", recorded)
	}
}

// TestARoleThatBoundATriggerFunctionGetsNoneOfTheOwnersRights has another role bind check_scope_owe_link to a temporary
// table before the migration. The table's issue key casts to text through that role's own function, which runs with the
// rights that the trigger function has. The control gives the twelve functions to their owner and does nothing before it:
// then that role's function writes a table that only the owner may write.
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
			text, err := MigrationText(checkScopeOwnersVersion)
			if err != nil {
				t.Fatal(err)
			}
			rights := slices.DeleteFunc(pgmigrate.Statements(text), func(statement string) bool { return strings.HasPrefix(statement, "do ") })
			_, err = database.Pool.Exec(t.Context(), strings.Join(rights, ";\n"))
			return err
		}, false},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := openMigratedTestStore(t, migrationBefore(t, checkScopeOwnersVersion))
			execFixture(t, ctx, database, "make the table that only the owner writes", `create table owner_only (written_by text not null)`)
			execFixture(t, ctx, database, "let the reader make temporary tables", readerMakesTemporaryTables)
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
			before := publicFunctionRights(t, database, `true`)

			err := change.apply(t, database)
			if change.refused {
				requireTheOwnersMigrationRefused(t, database, err, before, "bound_link on "+schema+".bound", "public.check_scope_owe_link()")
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

// TestTheOwnersMigrationNamesEveryTriggerOnATableOfAnotherOwner: the function need not be one of the twelve, and the
// table can stand in any schema. A disabled trigger counts, because the table's owner can enable it.
func TestTheOwnersMigrationNamesEveryTriggerOnATableOfAnotherOwner(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, checkScopeOwnersVersion))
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
	before := publicFunctionRights(t, database, `true`)

	err := database.MigrateThrough(ctx, checkScopeOwnersVersion)
	requireTheOwnersMigrationRefused(t, database, err, before,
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

// TestTheOwnersMigrationLeavesNoTriggerFunctionToPublic tries to bind every trigger function of public as a role that may
// make temporary tables. The one function that the owner granted to that role by name stays bindable.
func TestTheOwnersMigrationLeavesNoTriggerFunctionToPublic(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const ordinary = `p.prorettype <> 'trigger'::regtype`
	database := openMigratedTestStore(t, migrationBefore(t, checkScopeOwnersVersion))
	execFixture(t, ctx, database, "let the reader make temporary tables", readerMakesTemporaryTables)
	execFixture(t, ctx, database, "make functions of each right", triggerFunctionProbes)
	bindable := functionsTheReaderCanBind(t, database)
	for _, function := range []string{"check_scope_owe_link()", "issue_folds_write()", "probe_default()", "probe_granted()", "probe_named()"} {
		if !slices.Contains(bindable, function) {
			t.Fatalf("control: before the migration the reader cannot bind %s, so the test shows no right taken away", function)
		}
	}
	for _, function := range []string{"priority_members_event_hour()", "probe_revoked()"} {
		if slices.Contains(bindable, function) {
			t.Fatalf("control: before the migration the reader can bind %s, which PUBLIC may not execute", function)
		}
	}
	before := publicFunctionRights(t, database, ordinary)

	if err := database.MigrateThrough(ctx, checkScopeOwnersVersion); err != nil {
		t.Fatal(err)
	}
	if bindable := functionsTheReaderCanBind(t, database); !slices.Equal(bindable, []string{"probe_named()"}) {
		t.Errorf("after the migration the reader can bind %q, want probe_named() alone", bindable)
	}
	if diff := dbcompare.SchemaDiff(before, publicFunctionRights(t, database, ordinary)); diff != "" {
		t.Errorf("the migration changed functions that no trigger can run:\n%s", diff)
	}
}

// TestTheOwnersMigrationsDownFileGivesBackWhatStoodBefore compares every function of public: its rights, its settings,
// its comment and who may execute it. One function is dropped between the two files. The up file then applies again.
func TestTheOwnersMigrationsDownFileGivesBackWhatStoodBefore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, checkScopeOwnersVersion))
	execFixture(t, ctx, database, "make functions of each right", triggerFunctionProbes)
	const standing = `p.proname <> 'probe_gone'`
	before := publicFunctionRights(t, database, standing)
	if err := database.MigrateThrough(ctx, checkScopeOwnersVersion); err != nil {
		t.Fatal(err)
	}
	migrated := publicFunctionRights(t, database, standing)
	if migrated == before {
		t.Fatal("control: the migration changed no function, so the comparison proves nothing")
	}
	execFixture(t, ctx, database, "replace a function whose old marker must not restore its right", `
		drop function public.probe_gone();
		create function public.probe_gone() returns trigger language plpgsql as $$ begin return null; end $$;
		revoke execute on function public.probe_gone() from public;
		comment on function public.probe_gone() is 'A replacement without the old grant'`)
	down, err := migrationFiles.ReadFile("migrations/" + checkScopeOwnersDown)
	if err != nil {
		t.Fatal(err)
	}
	if err := runDownFile(ctx, connectForTest(t, ctx, database), checkScopeOwnersDown, string(down)); err != nil {
		t.Fatal(err)
	}
	if allowed := readText(t, database, `select has_function_privilege('dispatch_reader', 'public.probe_gone()', 'EXECUTE')::text`); allowed != "false" {
		t.Errorf("the down file restored a right whose marker was lost: executable = %s", allowed)
	}
	if comment := readText(t, database, `select obj_description('public.probe_gone()'::regprocedure, 'pg_proc')`); comment != "A replacement without the old grant" {
		t.Errorf("the down file changed the replacement's comment: %q", comment)
	}
	if diff := dbcompare.SchemaDiff(before, publicFunctionRights(t, database, standing)); diff != "" {
		t.Errorf("the down file does not give back the functions that stood before:\n%s", diff)
	}
	execFixture(t, ctx, database, "make the dropped function again",
		`drop function public.probe_gone();
		create function public.probe_gone() returns trigger language plpgsql as $$ begin return null; end $$`)
	if err := database.MigrateThrough(ctx, checkScopeOwnersVersion); err != nil {
		t.Fatalf("apply the migration again after its down file: %v", err)
	}
	if diff := dbcompare.SchemaDiff(migrated, publicFunctionRights(t, database, standing)); diff != "" {
		t.Errorf("the migration applied again leaves other functions than the first time:\n%s", diff)
	}
}
