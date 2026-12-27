package checkapply

import (
	"slices"
	"testing"
)

func requireChecksForPR(t *testing.T, doc Doc, repo, branch string, want []string) {
	t.Helper()
	if got := ChecksForPR(doc, repo, branch); !slices.Equal(got, want) {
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

func TestChecksForPRKeepsApplicabilityWithinRepository(t *testing.T) {
	t.Parallel()
	doc := DocOf([]Check{
		{ID: "whole", When: "before_merge", CIRepo: "acme/one"},
		{ID: "part", When: "before_merge", Branches: []string{"acme/one:part"}},
		{ID: "later", When: "after_merge", Branches: []string{"later"}},
	})
	for _, row := range []struct {
		name, repo, branch string
		applicable         []string
	}{
		{"named part", "acme/one", "part", []string{"part"}},
		{"unnamed delivery", "acme/one", "main", []string{"whole"}},
		{"named only by after_merge", "acme/one", "later", nil},
		{"no applicable check", "acme/two", "part", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireChecksForPR(t, doc, row.repo, row.branch, row.applicable)
		})
	}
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
	requireChecksForPR(t, qualified, "ACME/ONE", "plain", []string{"part"})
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

	invalidQualified := DocOf([]Check{
		{ID: "invalid", When: "before_merge", CIRepo: "acme/..", Branches: []string{"acme/widgets:part"}},
		{ID: "whole", When: "before_merge"},
	})
	requireChecksForPR(t, invalidQualified, "acme/widgets", "part", []string{"invalid"})
	requireChecksForPR(t, invalidQualified, "acme/gadgets", "part", []string{"invalid", "whole"})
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
