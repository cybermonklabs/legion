//go:build testhooks

package delivery

import (
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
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
