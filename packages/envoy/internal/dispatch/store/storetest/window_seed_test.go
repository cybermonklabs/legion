package storetest

import "testing"

func TestASeededWindowNamesItsBranchAndItsNewestCommit(t *testing.T) {
	t.Parallel()
	database := Open(t)
	for _, seeded := range []struct{ branch, commit, want string }{
		{"main", "c1", "main main c1 c1"},
		{"trunk", "c2", "trunk trunk c2 c2"},
		{"next", "", "next next unknown "},
	} {
		if _, err := database.Pool.Exec(t.Context(), WindowSeed(`
			insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at) values ($1, $2, $3, '{}', now())
			on conflict (repo) do update set followed_branch = excluded.followed_branch, followed_commit = excluded.followed_commit`),
			"acme/widgets", seeded.branch, seeded.commit); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := database.Pool.QueryRow(t.Context(), `select concat_ws(' ', d.default_branch, w.followed_branch, coalesce(tip.sha, 'unknown'), w.followed_commit)
			from merge_window_repositories w join repository_default_branches d using (repo)
			left join workflow_task_readiness_base_tips tip on tip.repo = d.repo and tip.base_ref = d.default_branch`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != seeded.want {
			t.Errorf("the facts after the seed of %q at %q are %q, want %q", seeded.branch, seeded.commit, got, seeded.want)
		}
	}
}
