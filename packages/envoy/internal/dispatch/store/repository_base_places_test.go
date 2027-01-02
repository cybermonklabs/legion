package store

import (
	"strings"
	"testing"
)

const repositoryBasePlaces, windowFollowed = 20270102041000, 20270102041100

func basePlacesOf(repository string) string {
	return strings.ReplaceAll(`select concat_ws(' | ',
		(select default_branch || to_char(read_at at time zone 'utc', ' HH24:MI') from repository_default_branches where repo = $1),
		(select string_agg(base_ref || ' ' || coalesce(left(sha, 2), 'not known') || to_char(observed_at at time zone 'utc', ' HH24:MI'), ', ' order by base_ref)
			from workflow_task_readiness_base_tips where repo = $1),
		(select 'followed ' || followed_branch || ' ' || coalesce(nullif(left(followed_commit, 2), ''), 'nothing') from merge_window_repositories where repo = $1))`, "$1", "'"+repository+"'")
}

// TestTheBaseOfARepositoryMovesToItsOnePlace migrates a database in which the two places of a
// repository's default branch, and those of its newest commit, were read at other times.
func TestTheBaseOfARepositoryMovesToItsOnePlace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openMigratedTestStore(t, migrationBefore(t, repositoryBasePlaces))
	execFixture(t, ctx, database, "store both places", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at, base_moved_at) values
			('acme/window-later', 'main', repeat('c1', 20), '{}', '2027-01-01 12:00+00', null),
			('acme/branch-later', 'main', repeat('c1', 20), '{}', '2027-01-01 11:00+00', null),
			('acme/not-known', 'main', repeat('c1', 20), '{}', '2027-01-01 11:00+00', '2027-01-01 11:30+00'),
			('acme/moved-later', 'main', repeat('c2', 20), '{}', '2027-01-01 11:00+00', '2027-01-01 12:00+00'),
			('acme/no-commit', 'main', '', '{}', '2027-01-01 11:00+00', null);
		insert into repository_default_branches (repo, default_branch, read_at) values
			('acme/window-later', 'old', '2027-01-01 11:00+00'), ('acme/branch-later', 'trunk', '2027-01-01 12:00+00'),
			('acme/not-known', 'main', '2027-01-01 11:00+00'), ('acme/outside', 'main', '2027-01-01 11:00+00');
		insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) values
			('acme/not-known', 'main', null, '2027-01-01 12:00+00'), ('acme/moved-later', 'main', repeat('c1', 20), '2027-01-01 11:30+00'),
			('acme/outside', 'main', repeat('c3', 20), '2027-01-01 11:00+00')`)
	if err := database.MigrateThrough(ctx, windowFollowed); err != nil {
		t.Fatal(err)
	}
	for repository, want := range map[string]string{
		"acme/window-later": "main 12:00 | main c1 12:00 | followed main c1",
		"acme/branch-later": "trunk 12:00 | main c1 11:00 | followed main c1",
		"acme/not-known":    "main 11:00 | main not known 12:00 | followed main c1",
		"acme/moved-later":  "main 11:00 | main c2 12:00 | followed main c2",
		"acme/no-commit":    "main 11:00 | followed main nothing",
		"acme/outside":      "main 11:00 | main c3 11:00",
	} {
		if got := readText(t, database, basePlacesOf(repository)); got != want {
			t.Errorf("%s moved to %q, want %q", repository, got, want)
		}
	}
}

// TestAMoveOfTheBaseOwesTheChecksThatReadIt moves the default branch and its newest commit with the
// statements that Dispatch uses, and reads whose checks are judged again.
func TestAMoveOfTheBaseOwesTheChecksThatReadIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	execFixture(t, ctx, database, "store an issue of each branch", `
		insert into projects (key, name, default_assignee) values ('BASE', 'Base', 'alice');
		insert into issues (key, project_key, number, title, rank, created_by) values
			('BASE-1', 'BASE', 1, 'To main', 'a', '{"kind":"user","id":"alice"}'), ('BASE-2', 'BASE', 2, 'To release', 'b', '{"kind":"user","id":"alice"}');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, base_ref, attribution_complete) values
			('acme/widgets', 1, repeat('a', 40), 'open', 'BASE-1', 'main', true), ('acme/widgets', 2, repeat('b', 40), 'open', 'BASE-2', 'release', true);
		insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at) values ('acme/widgets', 'main', 'c1', '{}', now());
		insert into repository_default_branches (repo, default_branch, read_at) values ('acme/widgets', 'main', now());
		insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) values ('acme/widgets', 'main', 'c1', now());
		set local session_replication_role = replica;
		insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests)
			values ('BASE-1', gen_random_uuid(), gen_random_uuid(), true), ('BASE-2', gen_random_uuid(), gen_random_uuid(), true)`)
	const storesTip = `insert into workflow_task_readiness_base_tips as held (repo, base_ref, sha, observed_at) values ($1, $2, $3, clock_timestamp())
		on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = excluded.observed_at`
	for _, step := range []struct {
		name, statement string
		arguments       []any
		want, owed      string
	}{
		{"a push to the default branch", storesTip, []any{"main", "c2"}, "main | main c2 | followed main c1", "BASE-1"},
		{"the window follows it", `update merge_window_repositories set followed_commit = $2, base_moved_at = clock_timestamp() where repo = $1`, []any{"c2"},
			"main | main c2 | followed main c2", ""},
		{"a push to another branch", storesTip, []any{"release", "d1"}, "main | main c2, release d1 | followed main c2", ""},
		{"GitHub names another default branch", `update repository_default_branches set default_branch = $2, read_at = clock_timestamp() where repo = $1`, []any{"trunk"},
			"trunk | main c2, release d1 | followed main c2", "BASE-1"},
		{"GitHub names the branch again", `update repository_default_branches set default_branch = $2, read_at = clock_timestamp() where repo = $1`, []any{"main"},
			"main | main c2, release d1 | followed main c2", "BASE-1"},
		{"the window leaves the repository", `delete from merge_window_repositories where repo = $1`, nil, "main | main c2, release d1", ""},
		{"the window takes it up again", `insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at)
			values ($1, 'main', $2, '{}', now())`, []any{"c2"}, "main | main c2, release d1 | followed main c2", "BASE-1"},
	} {
		execFixture(t, ctx, database, "clear what is owed", `delete from check_states_owed`)
		if tag, err := database.Pool.Exec(ctx, step.statement, append([]any{"acme/widgets"}, step.arguments...)...); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: %d rows, %v, want one", step.name, tag.RowsAffected(), err)
		}
		if got := readText(t, database, `select regexp_replace((`+basePlacesOf("acme/widgets")+`), ' \d\d:\d\d', '', 'g')`); got != step.want {
			t.Errorf("after %q the places hold %q, want %q", step.name, got, step.want)
		}
		if got := readText(t, database, `select coalesce(string_agg(distinct issue_key, ' ' order by issue_key), '') from check_states_owed`); got != step.owed {
			t.Errorf("after %q the checks of %q are judged again, want %q", step.name, got, step.owed)
		}
	}
}
