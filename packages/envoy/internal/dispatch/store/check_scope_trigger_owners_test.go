package store

import (
	"cmp"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

// The writer is a role that every server of the tests has, with a login's rights on this database alone. The policy that
// hides rows from it is restrictive, so it also holds where the table has policies of its own.
const checkScopeWriter = `
	grant select, insert, update, delete on all tables in schema public to dispatch_reader;
	grant usage on all sequences in schema public to dispatch_reader;
	grant execute on all functions in schema public to dispatch_reader;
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
