package mergewindow

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// A git answer holds only where it was given: at the pull request's head, and, for a pull request
// into the default branch, at the head of that branch the caller judges it at with no layer below,
// or, for an upper layer of a stack, on the head of the layer under it the caller reads. An answer
// at another head of the default branch is stale in any snapshot, upper layers included.
func TestAGitAnswerHoldsOnlyWhereItWasGiven(t *testing.T) {
	t.Parallel()
	clean := func(below, base, branch string) *GitConflict {
		return &GitConflict{Head: "h", Below: below, Base: base, Branch: branch, Verdict: conflicts.VerdictClean}
	}
	for _, tc := range []struct {
		name, baseRef, at string
		answer            *GitConflict
		holds             bool
	}{
		{"into main at its head", "main", "m1", clean("", "m1", "main"), true},
		{"into main at another head of main", "main", "m2", clean("", "m1", "main"), false},
		{"into main, asked as an upper layer", "main", "m1", clean("l1", "m1", "main"), false},
		{"upper layer on the lower head read", "lower", "l1", clean("l1", "m1", "main"), true},
		{"upper layer on another lower head", "lower", "l2", clean("l1", "m1", "main"), false},
		{"upper layer asked with no layer below", "lower", "l1", clean("", "m1", "main"), false},
		{"at another head of the pull request", "main", "m1", &GitConflict{Head: "old", Base: "m1", Branch: "main", Verdict: conflicts.VerdictClean}, false},
		{"hypothetical best answer", "lower", "l2", &GitConflict{Head: "h", Verdict: conflicts.VerdictClean}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := PullRequest{Number: 1, Head: "h", BaseRef: tc.baseRef, GitConflict: tc.answer}
			if got := pr.gitCleanAt(tc.at); got != tc.holds {
				t.Fatalf("the answer %+v holds for #1 into %s at %s: %t; want %t", *tc.answer, tc.baseRef, tc.at, got, tc.holds)
			}
		})
	}

	s := Snapshot{DefaultBranch: "main", BaseSHA: "m2", PullRequests: []PullRequest{
		{Number: 1, Head: "h1", BaseRef: "main", GitConflict: &GitConflict{Head: "h1", Base: "m2", Branch: "main", Verdict: conflicts.VerdictClean}},
		{Number: 2, Head: "h2", BaseRef: "h1-ref", GitConflict: &GitConflict{Head: "h2", Below: "h1", Base: "m1", Branch: "main", Verdict: conflicts.VerdictClean}},
		{Number: 3, Head: "h3", BaseRef: "h1-ref", GitConflict: &GitConflict{Head: "h3", Below: "h1", Base: "m2", Branch: "main", Verdict: conflicts.VerdictClean}},
	}}
	kept := GitAnswersAt(s)
	if kept.PullRequests[0].GitConflict == nil || kept.PullRequests[1].GitConflict != nil || kept.PullRequests[2].GitConflict == nil {
		t.Fatalf("answers kept at main m2: %+v, %+v, %+v; want #1's and #3's, not #2's given at m1",
			kept.PullRequests[0].GitConflict, kept.PullRequests[1].GitConflict, kept.PullRequests[2].GitConflict)
	}
	if s.PullRequests[1].GitConflict == nil {
		t.Fatal("GitAnswersAt changed the snapshot it was given")
	}
}
