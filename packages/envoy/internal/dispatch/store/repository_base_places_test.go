package store

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

const repositoryBasePlaces = 20270102041000

func basePlacesOf(repository string) string {
	return strings.ReplaceAll(`select concat_ws(' | ',
		(select default_branch || to_char(read_at at time zone 'utc', ' HH24:MI') from repository_default_branches where repo = $1),
		(select string_agg(base_ref || ' ' || coalesce(left(sha, 2), 'not known') || to_char(observed_at at time zone 'utc', ' HH24:MI'), ', ' order by base_ref)
			from workflow_task_readiness_base_tips where repo = $1),
		(select 'followed ' || followed_branch || ' ' || coalesce(nullif(left(followed_commit, 2), ''), 'nothing') from merge_window_repositories where repo = $1))`, "$1", "'"+repository+"'")
}

// TestTheBaseOfARepositoryMovesToItsOnePlace migrates a database in which the two places of a
// repository's default branch, and those of its newest commit, were read at other times. Only the
// commit of acme/between was stored after the migration before it, so that one knows its last move.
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
			('acme/between', 'main', repeat('c2', 20), '{}', '2027-01-01 12:01+00', null),
			('acme/no-commit', 'main', '', '{}', '2027-01-01 11:00+00', null);
		insert into repository_default_branches (repo, default_branch, read_at) values
			('acme/window-later', 'old', '2027-01-01 11:00+00'), ('acme/branch-later', 'trunk', '2027-01-01 12:00+00'),
			('acme/not-known', 'main', '2027-01-01 11:00+00'), ('acme/outside', 'main', '2027-01-01 11:00+00');
		insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) values
			('acme/not-known', 'main', null, '2027-01-01 12:00+00'), ('acme/moved-later', 'main', repeat('c1', 20), '2027-01-01 11:30+00'),
			('acme/outside', 'main', repeat('c3', 20), '2027-01-01 11:00+00');
		update workflow_task_readiness_base_tips set pushed_sha = null, pushed_at = null;
		insert into workflow_task_readiness_base_tips (repo, base_ref, sha, observed_at) values
			('acme/between', 'main', repeat('c1', 20), '2027-01-01 12:00:30+00')`)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for repository, want := range map[string]string{
		"acme/window-later": "main 12:00 | main c1 12:00 | followed main c1",
		"acme/branch-later": "trunk 12:00 | main c1 11:00 | followed main c1",
		"acme/not-known":    "main 11:00 | main not known 12:00 | followed main c1",
		"acme/moved-later":  "main 11:00 | main c2 12:00 | followed main c2",
		"acme/between":      "main 12:01 | main c2 12:01 | followed main c2",
		"acme/no-commit":    "main 11:00 | followed main nothing",
		"acme/outside":      "main 11:00 | main c3 11:00",
	} {
		if got := readText(t, database, basePlacesOf(repository)); got != want {
			t.Errorf("%s moved to %q, want %q", repository, got, want)
		}
	}
	if got, want := readText(t, database, `select string_agg(repo || to_char(pushed_at at time zone 'utc', ' HH24:MI'), ', ' order by repo)
		from workflow_task_readiness_base_tips where pushed_at is not null`), "acme/between 12:01, acme/branch-later 11:00, acme/moved-later 12:00, acme/not-known 11:30, acme/window-later 12:00"; got != want {
		t.Errorf("the last moves are known of %q, want %q", got, want)
	}
}

const (
	olderFollowsPush = `update merge_window_repositories set base_sha = $3, base_moved_at = clock_timestamp()
		where repo = $1 and 'refs/heads/' || default_branch = $2 and base_sha = $4 and $4 <> ''`
	olderReadsWindow = `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ($1, $2, $3, '{}', statement_timestamp())
		on conflict (repo) do update set default_branch = excluded.default_branch,
			base_sha = case when merge_window_repositories.base_sha = $4 or merge_window_repositories.default_branch <> excluded.default_branch
				then excluded.base_sha else merge_window_repositories.base_sha end,
			read_at = excluded.read_at`
	followsPush = `update merge_window_repositories set followed_commit = $3, base_moved_at = clock_timestamp()
		where repo = $1 and 'refs/heads/' || followed_branch = $2 and followed_commit = $4 and $4 <> ''`
	namesBranch = `update repository_default_branches set default_branch = $2, read_at = clock_timestamp() where repo = $1`
	storesTip   = `insert into workflow_task_readiness_base_tips as held (repo, base_ref, sha, observed_at) values ($1, $2, $3, clock_timestamp())
		on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = excluded.observed_at`
)

// TestTheOlderBuildsBaseReachesItsOnePlace runs the statements of the release before, which names
// default_branch and base_sha of the merge window's row, between those of this one.
func TestTheOlderBuildsBaseReachesItsOnePlace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	execFixture(t, ctx, database, "store an issue of each branch", `
		insert into projects (key, name, default_assignee) values ('BASE', 'Base', 'alice');
		insert into issues (key, project_key, number, title, rank, created_by) values
			('BASE-1', 'BASE', 1, 'To main', 'a', '{"kind":"user","id":"alice"}'), ('BASE-2', 'BASE', 2, 'To release', 'b', '{"kind":"user","id":"alice"}');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, base_ref, attribution_complete) values
			('acme/widgets', 1, repeat('a', 40), 'open', 'BASE-1', 'main', true), ('acme/widgets', 2, repeat('b', 40), 'open', 'BASE-2', 'release', true);
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ('acme/widgets', 'main', 'c1', '{}', now());
		set local session_replication_role = replica;
		insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests)
			values ('BASE-1', gen_random_uuid(), gen_random_uuid(), true), ('BASE-2', gen_random_uuid(), gen_random_uuid(), true)`)
	type write struct {
		statement string
		arguments []any
	}
	for _, step := range []struct {
		name      string
		writes    []write
		want, old string
		owed      string
	}{
		{"the older build follows a push", []write{{olderFollowsPush, []any{"refs/heads/main", "c2", "c1"}}},
			"main | main c2 | followed main c2", "main c2", "BASE-1"},
		{"the older build reads a commit that no push named, in the minute after that push", []write{{olderReadsWindow, []any{"main", "c3", "c2"}}},
			"main | main c2 | followed main c3", "main c3", "BASE-1"},
		{"the older build reads it again a minute later", []write{{`update workflow_task_readiness_base_tips
			set observed_at = observed_at - interval '2 minutes', pushed_at = pushed_at - interval '2 minutes' where repo = $1`, nil},
			{`update merge_window_repositories set base_moved_at = base_moved_at - interval '2 minutes' where repo = $1`, nil},
			{olderReadsWindow, []any{"main", "c3", "c3"}}},
			"main | main c3 | followed main c3", "main c3", "BASE-1"},
		{"this build follows a push", []write{{followsPush, []any{"refs/heads/main", "c4", "c3"}}, {storesTip, []any{"main", "c4"}}},
			"main | main c4 | followed main c4", "main c4", "BASE-1"},
		{"the older build follows the push after it", []write{{olderFollowsPush, []any{"refs/heads/main", "c5", "c4"}}},
			"main | main c5 | followed main c5", "main c5", "BASE-1"},
		{"a push to another branch", []write{{storesTip, []any{"release", "d1"}}},
			"main | main c5, release d1 | followed main c5", "main c5", ""},
		{"GitHub names another default branch, and the older build still follows the one before",
			[]write{{namesBranch, []any{"trunk"}}, {olderFollowsPush, []any{"refs/heads/main", "c6", "c5"}}},
			"trunk | main c6, release d1 | followed main c6", "main c6", "BASE-1"},
		{"the window reads again and finds nothing new", []write{{`update merge_window_repositories set read_at = clock_timestamp() where repo = $1`, nil}},
			"trunk | main c6, release d1 | followed main c6", "main c6", ""},
		{"GitHub names the branch again", []write{{namesBranch, []any{"main"}}}, "main | main c6, release d1, trunk not known | followed main c6", "main c6", "BASE-1"},
		{"a read finds the commit of a push that did not come yet", []write{{storesTip, []any{"main", "c7"}}},
			"main | main c7, release d1, trunk not known | followed main c6", "main c6", "BASE-1"},
		{"the older build follows that push", []write{{olderFollowsPush, []any{"refs/heads/main", "c7", "c6"}}},
			"main | main c7, release d1, trunk not known | followed main c7", "main c7", "BASE-1"},
		{"a push comes after a lost one", []write{{`update workflow_task_readiness_base_tips
			set sha = null, pushed_sha = 'c9', observed_at = clock_timestamp(), pushed_at = clock_timestamp() where repo = $1 and base_ref = 'main'`, nil}},
			"main | main not known, release d1, trunk not known | followed main c7", "main c7", "BASE-1"},
		{"the older build reads the lost one from GitHub", []write{{olderReadsWindow, []any{"main", "c8", "c7"}}},
			"main | main not known, release d1, trunk not known | followed main c8", "main c8", "BASE-1"},
		{"the older build reads the last one", []write{{olderReadsWindow, []any{"main", "c9", "c8"}}},
			"main | main c9, release d1, trunk not known | followed main c9", "main c9", "BASE-1"},
		{"the window takes the repository up again", []write{{`delete from merge_window_repositories where repo = $1`, nil},
			{`insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at) values ($1, 'main', 'c9', '{}', now())`, nil}},
			"main | main c9, release d1, trunk not known | followed main c9", "main c9", "BASE-1"},
	} {
		execFixture(t, ctx, database, "clear what is owed", `delete from check_states_owed`)
		for _, w := range step.writes {
			if tag, err := database.Pool.Exec(ctx, w.statement, append([]any{"acme/widgets"}, w.arguments...)...); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("%s: %d rows, %v, want one", step.name, tag.RowsAffected(), err)
			}
		}
		if got := readText(t, database, `select regexp_replace((`+basePlacesOf("acme/widgets")+`), ' \d\d:\d\d', '', 'g')`); got != step.want {
			t.Errorf("after %q the places hold %q, want %q", step.name, got, step.want)
		}
		if got := readText(t, database, `select default_branch || ' ' || base_sha from merge_window_repositories`); got != step.old {
			t.Errorf("after %q the older build reads %q, want %q", step.name, got, step.old)
		}
		if got := readText(t, database, `select coalesce(string_agg(distinct issue_key, ' ' order by issue_key), '') from check_states_owed`); got != step.owed {
			t.Errorf("after %q the checks of %q are judged again, want %q", step.name, got, step.owed)
		}
	}
}

// TestTheOlderBuildsPushDoesNotWaitForAReadOfItsRepository holds the lock that the merge window's
// read takes first, the row of the default branch, while the older build follows a push.
func TestTheOlderBuildsPushDoesNotWaitForAReadOfItsRepository(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	execFixture(t, ctx, database, "store the repository", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ('acme/widgets', 'main', 'c1', '{}', now())`)
	if err := pgx.BeginFunc(ctx, database.Pool, func(read pgx.Tx) error {
		if _, err := read.Exec(ctx, namesBranch, "acme/widgets", "main"); err != nil {
			return err
		}
		if err := pgx.BeginFunc(ctx, database.Pool, func(push pgx.Tx) error {
			if _, err := push.Exec(ctx, `set local lock_timeout = '1s'`); err != nil {
				return err
			}
			_, err := push.Exec(ctx, olderFollowsPush, "acme/widgets", "refs/heads/main", "c2", "c1")
			return err
		}); err != nil {
			t.Errorf("the push beside the read: %v", err)
		}
		_, err := read.Exec(ctx, olderReadsWindow, "acme/widgets", "main", "c2", "c2")
		return err
	}); err != nil {
		t.Errorf("the read beside the push: %v", err)
	}
}
