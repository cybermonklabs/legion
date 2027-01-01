package mergewindow_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

// GitHub's review decision controls whether the higher-ranked pull request holds a conflicting one.
func TestMergeWindowHolderNeedsTheCodeOwnersApproval(t *testing.T) {
	t.Parallel()
	owned := func(decision string) func(*mergewindow.PullRequest) {
		return func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.Rules.Reviews = mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
			p.GitHubReadiness.Review = decision
		}
	}
	for _, row := range []struct {
		name    string
		change  func(*mergewindow.PullRequest)
		kind    mergewindow.VerdictKind
		title   string
		holding []int
	}{
		{"GitHub still requires a review", owned("REVIEW_REQUIRED"), mergewindow.Free, freeTitle(2), nil},
		{"GitHub reports approval", owned("APPROVED"), mergewindow.Held, "Held by #1", []int{1}},
		{"GitHub's review decision was not read", owned(""), mergewindow.NotJudged, "Not judged: #2 waits for whether #1 holds it; GitHub's review decision for #1", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(pull(1, issueAt("ACME", 20), row.change), pull(2, issueAt("ACME", 30)))
			verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
			requireKind(t, verdicts, 2, row.kind, row.title, row.holding...)
		})
	}
}
