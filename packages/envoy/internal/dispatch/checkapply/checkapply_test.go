package checkapply

import (
	"slices"
	"testing"
)

// requireChecksForPR is ChecksForPR at a head of repo's own pull request on branch: its head
// repository repo and its head branch branch.
func requireChecksForPR(t *testing.T, doc Doc, repo, branch string, want []string) {
	t.Helper()
	if got := ChecksForPR(doc, repo, repo, branch, branch); !slices.Equal(got, want) {
		t.Fatalf("ChecksForPR(%q, %q) = %v, want %v", repo, branch, got, want)
	}
}

func TestChecksForPRAppliesANamingCheckToItsBranchesAndTheOthersToTheRest(t *testing.T) {
	t.Parallel()
	doc := DocOf([]Check{
		{ID: "p1", When: "before_merge", Branches: []string{"legion/X-a"}},
		{ID: "w1", When: "before_merge"},
		{ID: "a1", When: "after_merge", Branches: []string{"legion/X-b"}},
	})
	requireChecksForPR(t, doc, "acme/one", "legion/X-a", []string{"p1"})
	requireChecksForPR(t, doc, "acme/one", "legion/X", []string{"w1"})
	requireChecksForPR(t, doc, "acme/one", "legion/X-b", nil)

	ordered := DocOf([]Check{
		{ID: "first", When: "before_merge", Branches: []string{"feature"}},
		{ID: "second", When: "before_merge", Branches: []string{"feature"}},
		{ID: "third", When: "before_merge"},
		{ID: "fourth", When: "before_merge"},
	})
	requireChecksForPR(t, ordered, "acme/one", "feature", []string{"first", "second"})
	requireChecksForPR(t, ordered, "acme/one", "other", []string{"third", "fourth"})
}

func TestChecksForPRMatchesAQualifiedBranchInItsRepositoryAlone(t *testing.T) {
	t.Parallel()
	doc := DocOf([]Check{
		{ID: "q", When: "before_merge", Branches: []string{"Acme/Two:legion/X-x"}},
		{ID: "w", When: "before_merge"},
	})
	requireChecksForPR(t, doc, "acme/two", "legion/X-x", []string{"q"})
	requireChecksForPR(t, doc, "ACME/TWO", "legion/X-x", []string{"q"})
	requireChecksForPR(t, doc, "acme/one", "legion/X-x", []string{"w"})
	requireChecksForPR(t, doc, "acme/two", "Legion/X-x", []string{"w"})
}

func TestChecksForPRKeepsACheckToItsCIRepository(t *testing.T) {
	t.Parallel()
	doc := DocOf([]Check{
		{ID: "r", When: "before_merge", CIRepo: "acme/one"},
		{ID: "s", When: "before_merge", CIRepo: "  Acme/One.git  "},
		{ID: "b", When: "before_merge", CIRepo: "acme/one", Branches: []string{"legion/X-a"}},
		{ID: "w", When: "before_merge"},
	})
	requireChecksForPR(t, doc, "acme/one", "legion/X", []string{"r", "s", "w"})
	requireChecksForPR(t, doc, "acme/two", "legion/X", []string{"w"})
	requireChecksForPR(t, doc, "acme/one", "legion/X-a", []string{"b"})
	requireChecksForPR(t, doc, "acme/two", "legion/X-a", []string{"w"})

	qualified := DocOf([]Check{
		{ID: "part", When: "before_merge", CIRepo: "Acme/One.git", Branches: []string{"ACME/ONE:feature", "acme/two:other", "plain"}},
		{ID: "whole", When: "before_merge"},
	})
	requireChecksForPR(t, qualified, "acme/one", "feature", []string{"part"})
	requireChecksForPR(t, qualified, "acme/one", "plain", []string{"part"})
	requireChecksForPR(t, qualified, "acme/one", "other", []string{"whole"})
	requireChecksForPR(t, qualified, "acme/two", "feature", []string{"whole"})
	requireChecksForPR(t, qualified, "acme/two", "plain", []string{"whole"})
	requireChecksForPR(t, qualified, "acme/two", "other", []string{"whole"})

	afterMerge := DocOf([]Check{
		{ID: "later", When: "after_merge", CIRepo: "acme/one", Branches: []string{"feature"}},
		{ID: "whole", When: "before_merge"},
	})
	requireChecksForPR(t, afterMerge, "acme/one", "feature", nil)
	requireChecksForPR(t, afterMerge, "acme/two", "feature", []string{"whole"})
}

func TestChecksForPRAppliesACheckWhoseCIRepoIsNoRepositoryToEveryPullRequest(t *testing.T) {
	t.Parallel()
	for _, repo := range []string{"acme", "acme/widgets/extra", "acme/.."} {
		t.Run(repo, func(t *testing.T) {
			doc := DocOf([]Check{{ID: "c1", When: "before_merge", CIRepo: repo}})
			requireChecksForPR(t, doc, "acme/gadgets", "legion/X", []string{"c1"})
			requireChecksForPR(t, doc, "acme/widgets", "legion/X", []string{"c1"})
		})
	}
	valid := DocOf([]Check{{ID: "c1", When: "before_merge", CIRepo: "acme/widgets"}})
	requireChecksForPR(t, valid, "acme/gadgets", "legion/X", nil)

	invalidWithBranches := DocOf([]Check{
		{ID: "invalid", When: "before_merge", CIRepo: "acme/..", Branches: []string{"part"}},
		{ID: "whole", When: "before_merge"},
	})
	requireChecksForPR(t, invalidWithBranches, "acme/gadgets", "part", []string{"invalid"})
	requireChecksForPR(t, invalidWithBranches, "acme/gadgets", "other", []string{"invalid", "whole"})
	requireChecksForPR(t, invalidWithBranches, "acme/widgets", "part", []string{"invalid"})
}

// A fork's parent's pull request's head commit is of the fork: a check's ci_repo may name the fork
// or the parent, and no third repository.
func TestChecksForPRMatchesACIRepoAgainstThePullRequestsRepositoryToo(t *testing.T) {
	t.Parallel()
	doc := DocOf([]Check{
		{ID: "parent", When: "before_merge", CIRepo: "Acme-Upstream/Widgets"},
		{ID: "fork", When: "before_merge", CIRepo: "acme/widgets"},
		{ID: "other", When: "before_merge", CIRepo: "acme/gadgets"},
		{ID: "whole", When: "before_merge"},
	})
	if got, want := ChecksForPR(doc, "acme-upstream/widgets", "acme/widgets", "", ""), []string{"parent", "fork", "whole"}; !slices.Equal(got, want) {
		t.Fatalf("at the parent's pull request: ChecksForPR = %v, want %v", got, want)
	}
	if got, want := ChecksForPR(doc, "acme/widgets", "acme/widgets", "", ""), []string{"fork", "whole"}; !slices.Equal(got, want) {
		t.Fatalf("control, at the fork's own pull request: ChecksForPR = %v, want %v", got, want)
	}
}

const (
	tableBParent = "acme-upstream/widgets"
	tableBFork   = "acme/widgets"
)

// TestEveryWrittenBranchEntryCountsWhereItsCheckCouldApply holds each reachable row of Table B
// (planB-tables.md): at the fork head of the parent's pull request acme-upstream/widgets#70, head
// acme/widgets on branch fix, in_repo false (ApplicabilityBranch ""), check X holds one entry and a
// ci_repo and check W no branches and no ci_repo. X applies as the row's "X applies" says, and W
// applies exactly where the row's "counts as named" is no. The fifteen rows with in_repo true are
// unreachable (Table B, changes 1 and 5) and have no case.
func TestEveryWrittenBranchEntryCountsWhereItsCheckCouldApply(t *testing.T) {
	t.Parallel()
	const fix, forkFix, parentFix = "fix", tableBFork + ":fix", tableBParent + ":fix"
	const invalid, other = "acme/..", "acme/gadgets"
	for _, row := range []struct {
		row, entry, ciRepo string
		applies, counts    bool
	}{
		{"B2", fix, "", false, false},
		{"B4", fix, invalid, true, false},
		{"B6", fix, tableBFork, false, false},
		{"B8", fix, tableBParent, false, false},
		{"B10", fix, other, false, false},
		{"B12", forkFix, "", true, true},
		{"B14", forkFix, invalid, true, true},
		{"B16", forkFix, tableBFork, true, true},
		{"B18", forkFix, tableBParent, true, true},
		{"B20", forkFix, other, false, false},
		{"B22", parentFix, "", false, false},
		{"B24", parentFix, invalid, true, false},
		{"B26", parentFix, tableBFork, false, false},
		{"B28", parentFix, tableBParent, false, false},
		{"B30", parentFix, other, false, false},
	} {
		doc := DocOf([]Check{
			{ID: "X", When: "before_merge", CIRepo: row.ciRepo, Branches: []string{row.entry}},
			{ID: "W", When: "before_merge"},
		})
		got := ChecksForPR(doc, tableBParent, tableBFork, "", "fix")
		if applies := slices.Contains(got, "X"); applies != row.applies {
			t.Errorf("%s (entry %q, ci_repo %q): X applies %v, want %v (ChecksForPR = %v)", row.row, row.entry, row.ciRepo, applies, row.applies, got)
		}
		if wApplies := slices.Contains(got, "W"); wApplies != !row.counts {
			t.Errorf("%s (entry %q, ci_repo %q): W applies %v, want %v: the entry counts as named %v (ChecksForPR = %v)",
				row.row, row.entry, row.ciRepo, wApplies, !row.counts, row.counts, got)
		}
	}
}

// TestAForkQualifiedBranchRuleAppliesAtAForkHead is row B12: an entry qualified with the head's
// repository matches the real head branch, whatever in_repo says.
func TestAForkQualifiedBranchRuleAppliesAtAForkHead(t *testing.T) {
	t.Parallel()
	doc := DocOf([]Check{{ID: "p", When: "before_merge", Branches: []string{tableBFork + ":fix"}}, {ID: "w", When: "before_merge"}})
	if got := ChecksForPR(doc, tableBParent, tableBFork, "", "fix"); !slices.Equal(got, []string{"p"}) {
		t.Fatalf("at the fork head on fix: ChecksForPR = %v, want [p]", got)
	}
	if got := ChecksForPR(doc, tableBParent, tableBFork, "", "other"); !slices.Equal(got, []string{"w"}) {
		t.Fatalf("control, at the fork head on other: ChecksForPR = %v, want [w]", got)
	}
}

// TestAForkQualifiedBranchRuleDoesNotApplyToTheTargetsBranchOfTheSameName is the rule line's "where
// H is not P" clause at a base head: acme/widgets:fix names no branch of acme-upstream/widgets, so
// the parent's own pull request on its branch fix takes the other check.
func TestAForkQualifiedBranchRuleDoesNotApplyToTheTargetsBranchOfTheSameName(t *testing.T) {
	t.Parallel()
	doc := DocOf([]Check{{ID: "p", When: "before_merge", Branches: []string{tableBFork + ":fix"}}, {ID: "w", When: "before_merge"}})
	if got := ChecksForPR(doc, tableBParent, tableBParent, "fix", "fix"); !slices.Equal(got, []string{"w"}) {
		t.Fatalf("at the parent's own head on fix: ChecksForPR = %v, want [w]", got)
	}
}

// TestAnUnqualifiedBranchUnderACIRepoLeavesTheOtherCheckAtAForkHead is row B6: check p names branch
// fix under ci_repo the fork; at the fork head it neither applies nor counts as named, so w applies.
func TestAnUnqualifiedBranchUnderACIRepoLeavesTheOtherCheckAtAForkHead(t *testing.T) {
	t.Parallel()
	doc := DocOf([]Check{{ID: "p", When: "before_merge", CIRepo: tableBFork, Branches: []string{"fix"}}, {ID: "w", When: "before_merge"}})
	if got := ChecksForPR(doc, tableBParent, tableBFork, "", "fix"); !slices.Equal(got, []string{"w"}) {
		t.Fatalf("at the fork head: ChecksForPR = %v, want [w]", got)
	}
}

// TestABranchOfACheckOfAnotherCIRepoLeavesTheOtherCheckAtAForkHead is row B20: a fork-qualified
// entry of a check whose ci_repo is a third repository neither applies nor counts as named.
func TestABranchOfACheckOfAnotherCIRepoLeavesTheOtherCheckAtAForkHead(t *testing.T) {
	t.Parallel()
	doc := DocOf([]Check{{ID: "p", When: "before_merge", CIRepo: "acme/gadgets", Branches: []string{tableBFork + ":fix"}}, {ID: "w", When: "before_merge"}})
	if got := ChecksForPR(doc, tableBParent, tableBFork, "", "fix"); !slices.Equal(got, []string{"w"}) {
		t.Fatalf("at the fork head: ChecksForPR = %v, want [w]", got)
	}
}

func TestRepoScope(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		input string
		repo  string
		valid bool
	}{
		{input: "  Acme/Widgets.GIT  ", repo: "acme/widgets", valid: true},
		{input: "", repo: "", valid: true},
		{input: " \t ", repo: "", valid: true},
		{input: " Acme/.. ", repo: "acme/..", valid: false},
		{input: " AcMe ", repo: "acme", valid: false},
		{input: "Acme/widgets/extra", repo: "acme/widgets/extra", valid: false},
		{input: "acme/.GIT", repo: "acme/.git", valid: false},
	} {
		t.Run(row.input, func(t *testing.T) {
			got, valid := RepoScope(row.input)
			if got != row.repo || valid != row.valid {
				t.Fatalf("RepoScope(%q) = (%q, %t), want (%q, %t)", row.input, got, valid, row.repo, row.valid)
			}
		})
	}
}

func TestChecksForPRReadsABranchEntryThatParsesToNothingAsNamingNoBranch(t *testing.T) {
	t.Parallel()
	doc := DocOf([]Check{
		{ID: "p", When: "before_merge", Branches: []string{"release/../broken"}},
		{ID: "w", When: "before_merge"},
	})
	requireChecksForPR(t, doc, "acme/one", "release/../broken", []string{"w"})
	requireChecksForPR(t, doc, "acme/one", "other", []string{"w"})
}
