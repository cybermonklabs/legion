package mergewindow_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// legionCodeOwners is cybermonklabs/legion's .github/CODEOWNERS as read on 2026-12-17.
const legionCodeOwners = "**/AGENTS.md @sjawhar\n**/ARCHITECTURE.md @sjawhar\n**/CLAUDE.md @sjawhar\n**/SKILL.md @sjawhar\nskills/ @sjawhar\n"

// A change to an owned file is ready, and so holds a conflicting pull request of lower rank, only
// with an approval of one of the file's owners at its head: approved by a writer who owns nothing
// it holds nothing, approved by its owner it holds, and with its owners not read it may be ready,
// so the lower one is not judged. The rule is Ready's, which the merge bot shares.
func TestMergeWindowHolderNeedsTheCodeOwnersApproval(t *testing.T) {
	t.Parallel()
	sets, missing := mergewindow.ParseCodeOwners(legionCodeOwners).Sets([]string{"skills/x/SKILL.md"}, nil)
	if len(sets) != 1 || missing != "" {
		t.Fatalf("skills/x/SKILL.md has the owner sets %+v (missing %q), want one", sets, missing)
	}
	owned := func(reviewer string, unread ...string) func(*mergewindow.PullRequest) {
		return func(p *mergewindow.PullRequest) {
			p.ReviewRules = mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
			p.CodeOwners = sets
			p.Approvals[0].Reviewer = reviewer
			p.Unread = unread
		}
	}
	for _, row := range []struct {
		name    string
		change  func(*mergewindow.PullRequest)
		kind    mergewindow.VerdictKind
		title   string
		holding []int
	}{
		{"approved at its head by a writer who owns nothing", owned("alice"), mergewindow.Free, freeTitle(2), nil},
		{"approved at its head by its owner", owned("sjawhar"), mergewindow.Held, "Held by #1", []int{1}},
		{"its owners not read", owned("sjawhar", mergewindow.UnreadCodeOwners), mergewindow.NotJudged, "", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := window(pull(1, issueRank(1, "ACME", "A"), row.change), pull(2, issueRank(2, "ACME", "A")))
			verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
			requireKind(t, verdicts, 2, row.kind, row.title, row.holding...)
		})
	}
}
