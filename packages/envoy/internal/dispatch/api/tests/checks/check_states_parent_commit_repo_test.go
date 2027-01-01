//go:build testhooks

package checks_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
)

// The check states settler, through its own compute and not a placement built by hand, publishes
// yes at the fork's head for a pass whose commit repository names the fork's parent, where the
// issue holds the parent's pull request read through the issue's own repository: the name the
// release before gives the fork's commit during a roll. Control: a pass with no commit repository
// at the same head, published yes in the same settle.
//
// Mutant: compute gives the placement no heads (the pass named by the parent is published no).
func TestTheSettlerPublishesThePassTheReleaseBeforeNamedByTheParent(t *testing.T) {
	t.Parallel()
	const own, parent = "acme/widgets", "acme-upstream/widgets"
	rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
	rig.Exec(t, `update projects set default_repo = $1 where key = $2`, own, apitest.CiJobProject)
	apitest.WriteHead(t, rig.Database, parent, 70, apitest.EachHeadH1, "open", rig.Issue)
	rig.Exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, own, parent)
	storedResult(t, rig, "k1", "tester", "pass", apitest.EachHeadH1, "")
	storedResult(t, rig, "k2", "tester", "pass", apitest.EachHeadH1, parent)
	testserver.SettleOwed(t, rig)
	wantPublished(t, "control: this release's pass, with no commit repository", rig, "k1", own, apitest.EachHeadH1, routeYes)
	wantPublished(t, "the release before's pass, its commit repository the parent", rig, "k2", own, apitest.EachHeadH1, routeYes)
}

// A result's commit repository that names a fork's parent is the issue's own repository where the
// issue holds a pull request of that parent read through the repository the issue resolves to, and
// links no pull request of it: such a name is the release before's for the fork's commit. Where the
// parent's pull request is read through another repository, or the issue links a pull request of
// the parent, the name is that repository's.
//
// Mutants: no test of the repository the pull request is read through; no test of the links.
func TestAParentReadThroughTheIssuesOwnRepositoryNamesItsOwnCommits(t *testing.T) {
	t.Parallel()
	const own, parent = "acme/widgets", "acme-upstream/widgets"
	held := delivery.AttributedHead{Repo: own, PullRepo: parent, Number: 1}
	for _, tc := range []struct {
		name  string
		heads []delivery.AttributedHead
		repo  string
		want  bool
	}{
		{"a parent's pull request read through the issue's repository", []delivery.AttributedHead{held}, "ACME-upstream/Widgets", true},
		{"no pull request of the repository", []delivery.AttributedHead{{Repo: own, Number: 2}}, parent, false},
		{"a parent's pull request read through another repository", []delivery.AttributedHead{{Repo: "other/widgets", PullRepo: parent, Number: 3}}, parent, false},
		{"a linked pull request of the parent beside it", []delivery.AttributedHead{held, {Repo: parent, LinkedRepo: parent, Number: 4}}, parent, false},
	} {
		if got := checkkit.ParentReadThroughOwnForTest(tc.heads, "ACME/widgets", tc.repo); got != tc.want {
			t.Errorf("%s: parentReadThroughOwn = %v, want %v", tc.name, got, tc.want)
		}
	}
}
