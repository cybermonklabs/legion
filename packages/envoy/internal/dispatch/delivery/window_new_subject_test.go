//go:build testhooks

package delivery

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestAnUnreadReviewDecisionDoesNotLoseANewSubject(t *testing.T) {
	ctx := t.Context()
	const repo = "acme/widgets"
	r, fake := newReadinessTestReconcile(t)
	p := readinessTestPull("MERGEABLE", "base")
	delete(p, "reviewDecision")
	fake.pulls = []map[string]any{p}
	if err := r.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.sweepGitHubReadiness(ctx); !errors.Is(err, errReadinessIncomplete) {
		t.Fatalf("the sweep treated a missing review decision as complete: %v", err)
	}
	s, err := NewAttributor().LoadEveryWindowSnapshot(ctx, r.pool, repo, r.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.PullRequests) != 1 || s.PullRequests[0].Number != 7 || s.PullRequests[0].Head != "head-7" {
		t.Fatalf("the observation gap lost the open head: %+v", s.PullRequests)
	}
	for _, got := range mergewindow.Evaluate(s, nil).Admissions {
		if got.Number == 7 && got.Kind == mergewindow.Free {
			t.Fatalf("the open head received an admission without a review decision: %+v", got)
		}
	}
}

// Once a readiness completion is recorded, an open pull request with no facts row, or with a facts
// row whose github_readiness is null or an empty object, stays unread for the window: GitHub's
// admission names an unread fact, and the window never admits it as free (agent-infra#28726).
func TestACompletedReadinessLeavesAnOpenPullRequestWithoutReadinessUnread(t *testing.T) {
	for _, kind := range []string{"no_facts_row", "null_readiness", "empty_readiness"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			const repo = "acme/widgets"
			r, fake := newReadinessTestReconcile(t)
			p := readinessTestPull("MERGEABLE", "base")
			p["statusCheckRollup"] = readinessCheckRollup("head-7", "ci-ok", "COMPLETED", "SUCCESS", 1)
			fake.pulls = []map[string]any{p}
			fake.readinessBranchRules = []any{readinessBranchRule("ci-ok")}
			primeReadiness(t, r)
			if _, got := readinessSnapshotOfSeven(t, ctx, r); !got.Ready {
				t.Fatalf("setup: #7 is not ready with its facts: %+v", got)
			}
			change := map[string]string{
				"no_facts_row":    `delete from pull_request_window_facts where repo = $1 and number = 7`,
				"null_readiness":  `update pull_request_window_facts set github_readiness = null where repo = $1 and number = 7`,
				"empty_readiness": `update pull_request_window_facts set github_readiness = '{}'::jsonb where repo = $1 and number = 7`,
			}[kind]
			if tag, err := r.pool.Exec(ctx, change, repo); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("setup: %s changed %d rows: %v", kind, tag.RowsAffected(), err)
			}
			if tag, err := r.pool.Exec(ctx, `update merge_window_repositories set github_readiness_complete_at = clock_timestamp()
				where repo = $1`, repo); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("setup: the completion was not recorded: %v", err)
			}
			s, err := NewAttributor().LoadEveryWindowSnapshot(ctx, r.pool, repo, windowSnapshotNow(t, ctx, r.pool))
			if err != nil {
				t.Fatal(err)
			}
			if s.GitHubReadinessCompleteAt == nil {
				t.Fatal("setup: the snapshot holds no readiness completion")
			}
			i := slices.IndexFunc(s.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 7 })
			if i < 0 {
				t.Fatalf("the open pull request left the snapshot: %+v", s.PullRequests)
			}
			pr := s.PullRequests[i]
			if pr.GitHubReadiness != nil {
				t.Fatalf("setup: #7 still holds readiness facts: %+v", pr.GitHubReadiness)
			}
			if got := mergewindow.GitHubAdmission(pr, s.BaseSHA, s.Producer, mergewindow.BranchRulesAdmission); got.Ready || got.Unread == "" {
				t.Fatalf("#7 without readiness facts = %+v, want an unread fact", got)
			}
			for _, got := range mergewindow.Evaluate(s, nil).Admissions {
				if got.Number == 7 && got.Kind == mergewindow.Free {
					t.Fatalf("the window admitted #7 as free without readiness facts: %+v", got)
				}
			}
		})
	}
}
