package store

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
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
			seed:      `update pull_request_heads set verified_head_repository = repo, verified_repository_head_sha = head_sha`,
			statement: `update pull_request_window_facts set cross_repository = true where repo = 'example/one' and number = 7`,
			want:      "HIDDEN-1",
		},
		{
			function:  "check_scope_owe_applicability",
			seed:      `delete from pull_request_window_facts`,
			statement: `update pull_request_heads set verified_head_repository = 'stranger/one', verified_repository_head_sha = head_sha where repo = 'example/one' and number = 7`,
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
			function: "repository_base_changed",
			seed: mergeWindowOfOne + `; ` + hidePullRequests + `;
				set local session_replication_role = replica;
				insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests) values ('HIDDEN-1', gen_random_uuid(), gen_random_uuid(), false)`,
			statement: `update workflow_task_readiness_base_tips set sha = repeat('e', 40), observed_at = clock_timestamp() where repo = 'example/one'`,
			want:      "HIDDEN-1",
			owedIn:    "check_states_owed",
		},
		{
			function: "repository_base_changed",
			seed: mergeWindowOfOne + `; ` + hidePullRequests + `;
				set local session_replication_role = replica;
				insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests) values ('HIDDEN-1', gen_random_uuid(), gen_random_uuid(), true)`,
			statement: `update workflow_task_readiness_base_tips set sha = repeat('e', 40), observed_at = clock_timestamp() where repo = 'example/one'`,
			want:      "HIDDEN-1",
			owedIn:    "check_states_owed",
		},
		{
			function: "repository_base_changed",
			seed: mergeWindowOfOne + `; ` + hidePullRequests + `;
				set local session_replication_role = replica;
				insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests) values ('HIDDEN-1', gen_random_uuid(), gen_random_uuid(), true)`,
			statement: `update repository_default_branches set default_branch = 'trunk' where repo = 'example/one'`,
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

const branchAnswers = `
	create table branch_answers as
	select 100 + row_number() over () as number, name, via, commit, event
	from (values (null), ('example/one'), ('Example/One'), ('example/former'), ('stranger/one'), ('')) names (name),
		(values (null), ('example/former')) vias (via),
		(values (null), (repeat('a', 40)), (repeat('b', 40))) commits (commit),
		(values (null), (timestamptz '2027-01-02'), (timestamptz '2027-01-01')) events (event);
	insert into issues (key, project_key, number, title, rank, created_by)
	select 'SEEN-' || number, 'SEEN', number, 'A pull request', to_char(number, 'FM00000000'), '{"kind":"user","id":"owner@example.com"}' from branch_answers;
	insert into pull_request_heads (repo, number, head_sha, state, issue_key, base_ref, attribution_complete, event_at, read_via)
	select 'example/one', number, repeat('a', 40), 'open', 'SEEN-' || number, 'main', true, '2027-01-02', via from branch_answers`

func TestEachRuleCallsTheSameBranchesForks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	execFixture(t, ctx, database, "seed", checkScopeSeed)
	execFixture(t, ctx, database, "seed the answers", branchAnswers)
	forks := func(rule string) string {
		t.Helper()
		return readText(t, database, `select coalesce(string_agg(format('%L read through %L', name, via), ', ' order by name, via), 'none')
			from branch_answers a join pull_request_heads h on h.repo = 'example/one' and h.number = a.number where `+rule)
	}
	const clear = `delete from check_state_pull_scope_owed`
	const owed = `exists (select from check_state_pull_scope_owed o where o.issue_key = h.issue_key)`
	execFixture(t, ctx, database, "clear what the seed owes", clear)
	execFixture(t, ctx, database, "answer for each branch", `update pull_request_heads h
		set verified_head_repository = a.name, verified_repository_head_sha = a.commit, verified_repository_event_at = a.event
		from branch_answers a where h.repo = 'example/one' and h.number = a.number`)
	const want = `'' read through 'example/former', '' read through NULL, 'example/former' read through NULL, ` +
		`'stranger/one' read through 'example/former', 'stranger/one' read through NULL`
	for _, rule := range []struct{ name, where string }{
		{"HeadFromFork", HeadFromFork},
		{"HeadCrossRepository", `(` + HeadCrossRepository + `) and lower(h.verified_head_repository) is distinct from lower(h.read_via)`},
		{"pull_request_head_in_repo", `not pull_request_head_in_repo(h.repo, h.number)`},
		{"check_scope_owe_branch_repository", owed},
	} {
		if got := forks(rule.where); got != want {
			t.Errorf("%s takes these branches as a fork's:\n%s\nwant\n%s", rule.name, got, want)
		}
	}
	execFixture(t, ctx, database, "clear what the answers owe", clear)
	execFixture(t, ctx, database, "send each pull request a later event", `update pull_request_heads set event_at = '2027-01-03' where repo = 'example/one' and number > 100`)
	if got := forks(HeadFromFork); got != "none" {
		t.Errorf("after a later event these branches are still a fork's: %s", got)
	}
	if got := forks(owed); got != want {
		t.Errorf("the later event owes the checks of\n%s\nwant those of\n%s", got, want)
	}
}

const readerMakesTemporaryTables = `
	do $$ begin execute format('grant temporary on database %I to dispatch_reader', current_database()); end $$`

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
