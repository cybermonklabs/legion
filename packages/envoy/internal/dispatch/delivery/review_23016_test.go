package delivery

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func reviewPush(t *testing.T, r *WindowReconcile, before, after string) {
	t.Helper()
	body := fmt.Sprintf(`{"kind":"push","repo":"acme/widgets","ref":"refs/heads/main","before":%q,"after":%q,"forced":"false","code_owners_owed":"false","pushed_at":%q}`,
		before, after, time.Now().UTC().Format(time.RFC3339))
	if wrote, err := RecordWindowEnvelope(t.Context(), r.pool, []string{"acme/widgets"}, body); err != nil || !wrote {
		t.Fatalf("record the push of main from %s to %s: wrote %t, %v", before, after, wrote, err)
	}
	if err := pgx.BeginFunc(t.Context(), r.pool, func(tx pgx.Tx) error {
		at := time.Now().UTC().Truncate(time.Second)
		return advanceWindowTaskBase(t.Context(), tx, "acme/widgets", "main", before, after, &at)
	}); err != nil {
		t.Fatal(err)
	}
}

// Finding A: a lost push that the window's own pass already found is taken back by a late answer.
func TestReviewALateAnswerTakesBackTheCommitThatThePassFound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, late, want string
	}{
		{"control: the late answer is the commit before the push", "base", "base-3"},
		{"the late answer is the commit of the push", "base-2", "base-3"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := baseRewriteRig(t)
			reviewPush(t, r, "base", "base-2")
			fake.mu.Lock()
			fake.base, fake.comparison = "base-3", "behind"
			fake.mu.Unlock()
			if err := callPastPageRetries(t, r, func() error { return r.Repair(t.Context()) }); err != nil {
				t.Fatal(err)
			}
			read := func() (string, string) {
				var followed string
				if err := r.pool.QueryRow(t.Context(), `select followed_commit from merge_window_repositories where repo = 'acme/widgets'`).Scan(&followed); err != nil {
					t.Fatal(err)
				}
				repository, err := ReadWindowRepository(t.Context(), r.pool, "acme/widgets")
				if err != nil {
					t.Fatal(err)
				}
				return followed, repository.BaseSHA
			}
			if followed, base := read(); followed != "base-3" || base != "base-3" {
				t.Fatalf("control: after the pass, the window follows %q and its readers get %q; want base-3", followed, base)
			}
			if err := pgx.BeginFunc(t.Context(), r.pool, func(tx pgx.Tx) error {
				_, err := RecordTaskBaseTip(t.Context(), tx, "acme/widgets", "main", row.late, time.Now())
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if followed, base := read(); base != row.want {
				t.Errorf("after a late answer %q, the window follows %q and its readers get %q; want %q", row.late, followed, base, row.want)
			}
		})
	}
}

// Finding B: the window is the first reader of a rename. A rename alone keeps the commit.
func TestReviewARenameThatTheWindowSeesFirstReadsAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, base string
	}{
		{"control: the new branch stands at another commit", "base-2"},
		{"the new branch stands at the same commit", "base"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := baseRewriteRig(t)
			_, before := windowReadAt(t, t.Context(), r.pool)
			fake.mu.Lock()
			lists := fake.listReads
			fake.reviewBranch, fake.base, fake.comparison = "trunk", row.base, "behind"
			fake.readinessRuleTime = func(string) {}
			fake.pulls = []map[string]any{windowTestPull(7, "trunk"), windowTestPull(8, "trunk")}
			fake.direct[7], fake.direct[8] = windowTestPull(7, "trunk"), windowTestPull(8, "trunk")
			fake.mu.Unlock()
			for range 2 {
				if err := callPastPageRetries(t, r, func() error { return r.Repair(t.Context()) }); err != nil {
					t.Fatal(err)
				}
			}
			var followed, bases string
			if err := r.pool.QueryRow(t.Context(), `select followed_branch, (select string_agg(number || ' ' || base_ref, ', ' order by number) from pull_request_heads
				where lower(repo) = 'acme/widgets') from merge_window_repositories where repo = 'acme/widgets'`).Scan(&followed, &bases); err != nil {
				t.Fatal(err)
			}
			_, after := windowReadAt(t, t.Context(), r.pool)
			owed, err := r.windowColdStartOwed(t.Context(), "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			lists = fake.listReads - lists
			fake.mu.Unlock()
			repository, err := ReadWindowRepository(t.Context(), r.pool, "acme/widgets")
			if err != nil {
				t.Fatal(err)
			}
			state := fmt.Sprintf("follows %s; the pull requests stand on %s; %d lists of the open ones; a whole read is owed %t; readiness counts as read %t",
				followed, bases, lists, owed, repository.GitHubReadinessCompleteAt != nil)
			t.Log(state)
			if !after.After(before) {
				t.Errorf("two passes after the rename, complete_read_at is still %v: the window read no whole repository again: %s", after, state)
			}
		})
	}
}

// Finding C: a force push of the new default branch is lost beside the rename.
func TestReviewALostForcePushBesideARenameIsFound(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"main", "trunk"} {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			r, fake := baseRewriteRig(t)
			if _, err := r.pool.Exec(t.Context(), `delete from pull_request_window_files where repo = 'acme/widgets'`); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(t.Context(), `insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
				values ('acme/widgets', 8, 'head-8', $1, '{a.go}', '', clock_timestamp())`, branch); err != nil {
				t.Fatal(err)
			}
			if err := pgx.BeginFunc(t.Context(), r.pool, func(tx pgx.Tx) error {
				_, err := RecordTaskBaseTip(t.Context(), tx, "acme/widgets", "trunk", "base", time.Now())
				return err
			}); err != nil {
				t.Fatal(err)
			}
			fake.mu.Lock()
			fake.reviewBranch, fake.base, fake.comparison = branch, "base-2", "diverged"
			fake.readinessRuleTime = func(string) {}
			fake.pulls = []map[string]any{windowTestPull(7, branch), windowTestPull(8, branch)}
			fake.direct[7], fake.direct[8] = windowTestPull(7, branch), windowTestPull(8, branch)
			fake.mu.Unlock()
			if err := callPastPageRetries(t, r, func() error { return r.Repair(t.Context()) }); err != nil {
				t.Fatal(err)
			}
			var followed string
			var marks, current int
			if err := r.pool.QueryRow(t.Context(), `select w.followed_branch || ' at ' || w.followed_commit,
				(select count(*) from merge_window_base_force_pushes p where p.repo = w.repo and p.base_ref = $1),
				(select count(*) from merge_window_current_file_lists f where f.repo = w.repo and f.number = 8 and f.base_ref = $1)
				from merge_window_repositories w where w.repo = 'acme/widgets'`, branch).Scan(&followed, &marks, &current); err != nil {
				t.Fatal(err)
			}
			if marks != 1 || current != 0 {
				t.Errorf("the window follows %s: %d marks of a force push of %s and %d file lists of #8 from before it still count; want one mark and none", followed, marks, branch, current)
			}
		})
	}
}
