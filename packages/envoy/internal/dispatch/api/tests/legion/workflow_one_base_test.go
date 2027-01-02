//go:build testhooks

package legion_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestEachGateNamesOneBranchAndOneCommit renames the default branch of a repository, loses one push
// to it, and lets GitHub answer late. After each step the merge window, the gates of a task and the
// merge bot name one branch and one commit of it, or all say that the commit is not known. A gate
// names a commit by taking a readiness that GitHub answered there, and by taking no other.
func TestEachGateNamesOneBranchAndOneCommit(t *testing.T) {
	t.Parallel()
	r := newApprovedJoin(t)
	ctx, pool := t.Context(), r.Database.Pool
	const repo, number = mergewindowtest.Repo, joinOutputPull
	next := func(parent, name string) string {
		return r.Commit(t, parent, "Write "+name, map[string]string{name + ".txt": name})
	}
	c1 := r.Base
	c2 := next(c1, "c2")
	t1 := c2
	t2 := next(t1, "t2")
	t3 := next(t2, "t3")
	t4 := next(t3, "t4")
	t5 := next(t4, "t5")
	r.H.GitHub.AnswerComparisons("behind")
	apitest.SeedExec(t, r.Database, "let the task's gates read the readiness of the repository", `
		insert into workflow_task_readiness_repositories (repo) values ($1) on conflict do nothing`, repo)
	apitest.SeedExec(t, r.Database, "link the pull request to its issue, so that the merge bot takes it", `
		insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, r.Issue.Key, fmt.Sprintf("https://github.com/%s/pull/%d", repo, number))
	r.H.Reconcile()

	lateAnswer := func(commit string) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := delivery.RecordTaskBaseTip(ctx, tx, repo, "trunk", commit, r.Clock(t).Add(10*time.Second))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		name           string
		do             func()
		branch, commit string
		read           bool
	}{
		{"a push to main", func() { r.H.PushMain(c1, c2) }, "main", c2, true},
		{"GitHub answers another default branch, and a push to it comes in", func() {
			r.H.GitHub.RenameDefaultBranch("trunk")
			r.H.Retarget(number, "trunk")
			if err := delivery.RecordRepositoryBranchForTest(ctx, pool, api.ServerDepsForTest(r.Served).Events, repo, "trunk", r.Clock(t)); err != nil {
				t.Fatal(err)
			}
			r.H.PushBranch("trunk", t1, t2)
		}, "trunk", t2, false},
		{"the window reads the repository", r.H.Reconcile, "trunk", t2, true},
		{"one push is lost, and the next comes in", func() {
			r.H.MoveMain(t3)
			r.H.PushBranch("trunk", t3, t4)
		}, "trunk", "", true},
		{"GitHub answers late with the lost push", func() { lateAnswer(t3) }, "trunk", "", true},
		{"a joined task settles", func() {
			tree := r.Git(t, "merge-tree", "--write-tree", t4, r.head)
			r.Transport.PreviewPath = fmt.Sprintf("commits/refs/pull/%d/merge", number)
			r.Transport.PreviewCommit = r.Git(t, "commit-tree", tree, "-p", t4, "-p", r.head, "-m", "Test the pull request merge")
			r.settle(t)
		}, "trunk", t4, true},
		{"a push comes in, and GitHub answers late with the one before", func() {
			r.H.PushBranch("trunk", t4, t5)
			lateAnswer(t4)
		}, "trunk", t5, true},
		{"the window reads while GitHub still answers the push before", func() {
			r.H.MoveMain(t4)
			r.H.Reconcile()
		}, "trunk", t5, true},
	} {
		step.do()
		window, err := delivery.ReadWindowRepository(ctx, pool, repo)
		if err != nil || window == nil {
			t.Fatalf("%s: read the window's repository: %+v, %v", step.name, window, err)
		}
		if window.DefaultBranch != step.branch || window.BaseSHA != step.commit || (window.CompleteReadAt != nil) != step.read {
			t.Errorf("%s: the window names %s at %q and counts as read %t; want %s at %q and %t",
				step.name, window.DefaultBranch, window.BaseSHA, window.CompleteReadAt != nil, step.branch, step.commit, step.read)
		}
		var branch, commit string
		if err := pool.QueryRow(ctx, `select coalesce(`+store.RepositoryDefaultBranch+`, ''), coalesce(`+store.RecordedDefaultBranchTip+`, '')
			from pull_request_heads h `+store.PullRequestDefaultBranchJoins+` where h.repo = $1 and h.number = $2`, repo, number).Scan(&branch, &commit); err != nil {
			t.Fatal(err)
		}
		if branch != step.branch || commit != step.commit {
			t.Errorf("%s: a joined task's gate names %s at %q; want %s at %q", step.name, branch, commit, step.branch, step.commit)
		}
		var want, task, bot []string
		if step.commit != "" {
			want = []string{step.commit}
		}
		for _, answered := range slices.Compact([]string{c1, c2, t2, t3, t4, t5}) {
			apitest.SeedExec(t, r.Database, "have GitHub answer a readiness at "+answered, `
				update pull_request_window_facts set github_readiness = jsonb_build_object('head', $3::text, 'base_ref', $4::text, 'base', $5::text,
					'conflict', 'MERGEABLE', 'review', 'NONE', 'open_review_requests', 0, 'read_at', clock_timestamp(),
					'repository_id', $6::bigint, 'pull_id', $7::bigint,
					'rules', jsonb_build_object('ref', $4::text, 'required', '[]'::jsonb, 'checks', jsonb_build_object('read', true),
						'reviews', jsonb_build_object('approvals', 0), 'read_at', clock_timestamp()))
				where repo = $1 and number = $2`,
				repo, number, r.head, step.branch, answered, mergewindowtest.RepositoryID, mergewindowtest.PullRequestID(number))
			workflow := r.Workflow(t)
			if pull := workflow.Pull(repo, number); pull == nil || pull.GitHubReadiness == nil {
				t.Fatalf("%s: the workflow answers no readiness of #%d: %+v", step.name, number, pull)
			} else if pull.GitHubReadiness.State == report.GitHubReadinessYes {
				task = append(task, answered)
			}
			observed, err := mergebotstore.New(pool).LandingObservations(ctx, repo, []int{number})
			if err != nil {
				t.Fatal(err)
			}
			if _, takes := observed[number]; takes {
				bot = append(bot, answered)
			}
		}
		if !slices.Equal(task, want) || !slices.Equal(bot, want) {
			t.Errorf("%s: a task is ready at %q, and the merge bot takes the readiness at %q; want both at %q", step.name, task, bot, want)
		}
		if t.Failed() {
			return
		}
	}
}
