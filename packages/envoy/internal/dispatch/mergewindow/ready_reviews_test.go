package mergewindow_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

const legionCodeOwners = "**/AGENTS.md @sjawhar\n**/ARCHITECTURE.md @sjawhar\n**/CLAUDE.md @sjawhar\n**/SKILL.md @sjawhar\nskills/ @sjawhar\n"

func TestMergeWindowHolderNeedsTheCodeOwnersApproval(t *testing.T) {
	t.Parallel()
	sets := mergewindow.ParseCodeOwners(legionCodeOwners).Sets([]string{"skills/x/SKILL.md"})
	if len(sets) != 1 {
		t.Fatalf("skills/x/SKILL.md has the owner sets %+v, want one", sets)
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
			s := window(pull(1, issueAt("ACME", 20), row.change), pull(2, issueAt("ACME", 30)))
			verdicts := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
			requireKind(t, verdicts, 2, row.kind, row.title, row.holding...)
		})
	}
}

func TestMergeWindowNotJudgedSummaryExplainsUnreadCodeOwners(t *testing.T) {
	t.Parallel()
	s := window(pull(1, issueAt("ACME", 20), func(p *mergewindow.PullRequest) {
		p.ReviewRules = mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
		p.Unread = []string{mergewindow.UnreadCodeOwners}
	}), pull(2, issueAt("ACME", 30)))
	heads := mergewindow.Evaluate(s, answer(s, conflictEdges(headOf(1), headOf(2))...)).Heads
	h, v := verdictOf(t, heads, 2)
	const title = "Not judged: #2 waits for whether #1 holds it; changed files or CODEOWNERS data for #1"
	const reason = "Dispatch could not read the changed files or CODEOWNERS data it needs to determine the code owners for #1."
	if h.Conclusion != "action_required" || v.Kind != mergewindow.NotJudged || h.Title != title || !strings.Contains(h.Summary, reason) {
		t.Fatalf("got conclusion %q, kind %v, title %q, summary %q; want Not judged with action_required, title %q and sentence %q",
			h.Conclusion, v.Kind, h.Title, h.Summary, title, reason)
	}
}
