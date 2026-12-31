//go:build testhooks

// The merge gate counts an ordinary pass recorded under the issue's link to an installed parent's
// pull request at that pull request alone (parent_pull_request_linked_pass_test.go): a row of the
// parent the issue does not link, open at the same head, and another repository's pass at that head
// are no evidence there. This is the branch's rule, not main's: main's gate read a named commit
// through a basis that names no repository and counted any result at it (review round 1, finding 4;
// HIGH 3 of POLL's acceptance of 2a27f732), so this test fails on main by design and is kept out of
// the file that runs on main.
package checks_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
)

// TestAnUnlinkedParentRowOrAThirdRepositoryAtTheLinkedHeadTakesNoPassAtTheGate: the issue resolves
// to a third repository. Beside the parent's #70, which the issue links, the parent's #71 is
// credited to the issue by attribution alone and is open at the same head, the fork's commit. The
// gate's read of #70 counts the tester's passes of lp and ln, written under the link, and its read
// of #71 counts neither: the link is #70's. lo's pass, naming another repository, and lf's, naming
// the fork under a ci_repo of the parent, count at neither.
//
// With the issue in a third repository, the parent's name of the commit is not the issue's own at
// #71 (parentReadThroughOwn), so the link alone decides there.
//
// Control: the read of #70 counting lp and ln in the same run.
//
// Mutants: the predicate takes a row the issue does not link (M-LinkedAnyRow), or a pass naming any
// repository (M-LinkedAnyCommitRepo); the gate compares the pass with the fork alone
// (M-LinkedGateDrops).
func TestAnUnlinkedParentRowOrAThirdRepositoryAtTheLinkedHeadTakesNoPassAtTheGate(t *testing.T) {
	t.Parallel()
	r := newLinkedPassRig(t, linkedPassThird)
	linkedPassHead(t, r.CheckStatesRig, 71, r.Issue)
	gate := apiMoveDelivery.NewGateReader(*api.ServerDepsForTest(r.Served), nil)
	for _, tc := range []struct {
		number  int
		failing map[string]bool
	}{
		{70, map[string]bool{"lp": false, "ln": false, "lf": true, "lo": true}},
		{71, map[string]bool{"lp": true, "ln": true, "lf": true, "lo": true}},
	} {
		got, err := gate.ResultsAt(t.Context(), r.Issue, apitest.EachHeadH1, linkedPassParent, "main", tc.number)
		if err != nil || !got.Read {
			t.Errorf("the gate's read of %s#%d at %.7s: %+v, %v; want read results", linkedPassParent, tc.number, apitest.EachHeadH1, got, err)
			continue
		}
		for _, check := range []string{"lp", "ln", "lf", "lo"} {
			if failing := slices.Contains(got.Failing, check); failing != tc.failing[check] {
				t.Errorf("%s at %s#%d: the gate lists it failing %v (%v), want %v", check, linkedPassParent, tc.number, failing, got.Failing, tc.failing[check])
			}
		}
	}
}
