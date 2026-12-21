package mergewindow

import "testing"

func TestDecisionJournalUsesObservedConflictAtTheCurrentBase(t *testing.T) {
	t.Parallel()
	p := PullRequest{Number: 1, Head: "head", BaseRef: "main",
		GitHubReadiness: &GitHubReadiness{Head: "head", BaseRef: "main", Base: "base", Conflict: MergeableYes}}
	s := Snapshot{DefaultBranch: "main", BaseSHA: "base", PullRequests: []PullRequest{p}}
	e := Evaluation{Heads: []HeadVerdict{{Head: p.Head, PullRequests: []PullRequestVerdict{{Number: p.Number, Kind: Free}}}}}
	checkConflict := func(want string) {
		t.Helper()
		got := decisionsOf(s, e)
		if len(got) != 1 || got[0].number != 1 || got[0].head != "head" || got[0].mergeable != want {
			t.Errorf("journal decision %+v, want #1 at head with conflict %q", got, want)
		}
	}
	checkConflict(MergeableYes)
	p.GitHubReadiness.Conflict = MergeableConflicting
	checkConflict(MergeableConflicting)
	s.BaseSHA = "new-base"
	checkConflict(MergeableUnknown)
}
