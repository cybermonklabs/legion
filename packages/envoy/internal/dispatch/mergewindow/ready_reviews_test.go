package mergewindow_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// GitHub's review decision controls whether the higher-ranked pull request holds
// a conflicting one. The local owner's vote is deliberately left in the fixture.
func TestMergeWindowHolderNeedsTheCodeOwnersApproval(t *testing.T) {
	t.Parallel()
	sets := []mergewindow.CodeOwnerSet{{Path: "skills/x/SKILL.md", Owners: []string{"@sjawhar"}, Members: []string{"sjawhar"}}}
	owned := func(reviewer, decision string) func(*mergewindow.PullRequest) {
		return func(p *mergewindow.PullRequest) {
			p.ReviewRules = mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
			p.CodeOwners = sets
			p.Approvals[0].Reviewer = reviewer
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
		{"approved at its head by a writer who owns nothing", owned("alice", "REVIEW_REQUIRED"), mergewindow.Free, freeTitle(2), nil},
		{"approved at its head by its owner", owned("sjawhar", "APPROVED"), mergewindow.Held, "Held by #1", []int{1}},
		{"its owners not read", owned("sjawhar", ""), mergewindow.NotJudged, "Not judged: GitHub's review decision for #1", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(pull(1, issueAt("ACME", 20), row.change), pull(2, issueAt("ACME", 30)))
			verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
			requireKind(t, verdicts, 2, row.kind, row.title, row.holding...)
		})
	}
}
