//go:build testhooks

package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestARequestAsksAClosedTableOnlyForOneRepositoryOrPullRequest asks each function that reads a closed table for a request, as
// the role of a request. It answers for the repository or the pull request that it is given, and for one that no row holds as if
// nothing were recorded. No other login may call it, and it has the rights of the tables' owner under a fixed search path.
func TestARequestAsksAClosedTableOnlyForOneRepositoryOrPullRequest(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedQueueRows(t, database)
	execFixture(t, t.Context(), database, "what the merge window and the merge bot recorded", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, private) values
			('acme/widgets', 'trunk', 'base', '{}', now(), false), ('acme/secret', 'main', 'hidden-base', '{}', now(), true);
		insert into pull_request_heads (repo, number, head_sha, state) values ('acme/widgets', 7, 'seven', 'open');
		insert into pull_request_window_facts (repo, number, head_sha, draft, stack_head, stack_base, stack_base_ref, github_readiness)
			values ('acme/widgets', 7, 'seven', true, 'seven', 'below', 'trunk', '{"rules": {"ref": "trunk", "strict": true}, "base_ref": "below", "merge_commit": "landed", "merge_checks": []}');
		insert into pull_request_reviews (repo, number, reviewer, state, commit_sha, submitted_at, review_id) values ('acme/widgets', 7, 'bob', 'APPROVED', 'seven', now(), 1);
		insert into merge_bot_pull_request_claims (repo, number, head_sha, body_issue_key, head_in_repo) values ('acme/widgets', 7, 'seven', '', false)`)
	functions := map[string]string{}
	for _, read := range []struct{ function, statement, want string }{
		{"merge_window_default_branch(text)", `select string_agg(default_branch || ' ' || base_sha, ',') from merge_window_default_branch('Acme/Widgets')`, "trunk base"},
		{"merge_window_default_branch(text)", `select string_agg(default_branch, ',') from merge_window_default_branch('acme/unread')`, ""},
		{"merge_window_checks_publicly(text)", `select merge_window_checks_publicly('Acme/Widgets')::text`, "true"},
		{"merge_window_checks_publicly(text)", `select merge_window_checks_publicly('acme/secret')::text`, "false"},
		{"merge_window_checks_publicly(text)", `select merge_window_checks_publicly('acme/unread')::text`, "false"},
		{"pull_request_window_state(text, integer, text, text)", `select string_agg(head_sha || ' ' || draft || ' ' || rules_current, ',') from pull_request_window_state('acme/widgets', 7)`, "seven true false"},
		{"pull_request_window_state(text, integer, text, text)", `select string_agg(github_readiness::text, ',') from pull_request_window_state('acme/widgets', 7)`,
			`{"rules": {"strict": true}, "base_ref": "below"}`},
		{"pull_request_window_state(text, integer, text, text)", `select string_agg(rules_current::text, ',') from pull_request_window_state('acme/widgets', 7, 'below', 'seven')`, "true"},
		{"pull_request_window_state(text, integer, text, text)", `select string_agg(rules_current::text, ',') from pull_request_window_state('acme/widgets', 7, 'below', 'six')`, "false"},
		{"pull_request_window_state(text, integer, text, text)", `select string_agg(head_sha, ',') from pull_request_window_state('acme/widgets', 8)`, ""},
		{"pull_request_reviewed(text, integer)", `select pull_request_reviewed('acme/widgets', 7)::text`, "true"},
		{"pull_request_reviewed(text, integer)", `select pull_request_reviewed('acme/widgets', 8)::text`, "false"},
		{"pull_request_head_in_repo(text, integer)", `select pull_request_head_in_repo('acme/widgets', 7)::text`, "false"},
		{"pull_request_repository_proof(pull_request_heads)", `select pull_request_repository_proof(h)::text from (select (jsonb_populate_record(null::pull_request_heads,
			'{"repo": "acme/widgets", "number": 7}')).*) h`, ""},
	} {
		functions[read.function] = read.function
		inQueueTx(t, database, "", func(tx pgx.Tx) {
			queueRequest(t, tx)
			var got *string
			if err := tx.QueryRow(t.Context(), read.statement).Scan(&got); err != nil {
				t.Errorf("%s: %v", read.statement, err)
				return
			}
			if (got == nil) != (read.want == "") || got != nil && *got != read.want {
				t.Errorf("%s answers %v, want %q", read.statement, got, read.want)
			}
		})
	}
	for function := range functions {
		requireFunctionOfItsOwner(t, database, function, true)
	}
}

func requireFunctionOfItsOwner(t *testing.T, database *Store, function string, asked bool) {
	t.Helper()
	askers, others := "array['dispatch_app', 'dispatch_open']", "array['public', 'dispatch_reader', 'dispatch_row_limited']"
	if !asked {
		askers, others = "array[]::text[]", "array['public', 'dispatch_reader', 'dispatch_row_limited', 'dispatch_app', 'dispatch_open']"
	}
	faults := readNames(t, database.Pool, `select fault from pg_proc p cross join lateral (
			select 'it has the rights of its caller' where not p.prosecdef
			union all select 'its search path can change' where not coalesce(p.proconfig @> array['search_path=pg_catalog, public, pg_temp'], false)
			union all select login || ' may call it' from unnest(`+others+`) login where has_function_privilege(login, p.oid, 'execute')
			union all select login || ' may not call it' from unnest(`+askers+`) login where not has_function_privilege(login, p.oid, 'execute')
		) judged(fault) where p.oid = 'public.`+function+`'::regprocedure`)
	if len(faults) != 0 {
		t.Errorf("%s: %q", function, faults)
	}
}
