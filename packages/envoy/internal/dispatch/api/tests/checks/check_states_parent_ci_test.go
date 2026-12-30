//go:build testhooks

// A parent's pull request is keyed under the parent, and its head commit is the fork's (head_repo).
// GitHub runs a fork pull request's pull_request workflows in the parent, so the parent's CI record
// holds them. These tests read such a head through the results route, whose subject's basis names
// the parent's pull request, and the check states settler, which publishes at the commit's
// repository, the fork.
package checks_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const parentCIFork, parentCIParent = "acme/widgets", "acme-upstream/widgets"

func parentCIRig(t *testing.T, verification string) (*testserver.CheckStatesRig, http.Handler) {
	t.Helper()
	return parentCIRigShaped(t, verification, false)
}

func parentCIRigShaped(t *testing.T, verification string, readVia bool) (*testserver.CheckStatesRig, http.Handler) {
	t.Helper()
	rig := testserver.NewCheckStatesRig(t, verification)
	route := newRouteServer(t, rig)
	rig.Exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		rig.Issue, "https://github.com/"+parentCIParent+"/pull/70")
	apitest.WriteHead(t, rig.Database, parentCIParent, 70, apitest.EachHeadH1, "open", "")
	rig.Exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, parentCIFork, parentCIParent)
	if readVia {
		rig.Exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, parentCIFork, parentCIParent)
	}
	return rig, route
}

func wantAtParentHead(t *testing.T, what string, rig *testserver.CheckStatesRig, route http.Handler, check string, want stateAt) {
	t.Helper()
	subject, held := routeSubjects(t, route, rig.Issue, check, apitest.CiJobRepository)[parentCIParent+"@"+apitest.EachHeadH1]
	switch {
	case !held:
		t.Errorf("%s: the results route names no subject of %s at %s@%.7s", what, check, parentCIParent, apitest.EachHeadH1)
	case !subject.same(want):
		t.Errorf("%s: the results route answers %s at %s@%.7s %s, want %s", what, check, parentCIParent, apitest.EachHeadH1, subject, want)
	}
	wantPublished(t, what, rig, check, parentCIFork, apitest.EachHeadH1, want)
}

var (
	parentCIPass = stateAt{state: "yes", ciCase: "success", roles: []string{core.CiResultRoleForTest}}
	parentCIFail = stateAt{state: "no", reason: "fail", ciCase: "failure"}
)

// A check that names no ci_repo reads, at a parent's pull request's head, the parent's CI record
// where Dispatch holds any CI fact of the head there, and else the fork's: the parent's record alone
// holding a success passes; the parent's failure beside the fork's success fails; with no record of
// the parent, the fork's success passes.
//
// Mutant: both readers read the fork's record alone (the first two cases fail).
func TestAParentPullRequestsHeadReadsTheParentsCIRecordWhereItHoldsAny(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		parent, fork string
		want         stateAt
	}{
		{"the parent's record alone holds a success", "success", "", parentCIPass},
		{"the parent's record holds a failure, the fork's a success", "failure", "success", parentCIFail},
		{"no record of the parent, the fork's holds a success", "", "success", parentCIPass},
	} {
		for _, readVia := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, read_via %v", tc.name, readVia), func(t *testing.T) {
				t.Parallel()
				rig, route := parentCIRigShaped(t, apitest.CheckStatesWithCI, readVia)
				if tc.parent != "" {
					rig.Ci.Webhook(parentCIParent, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", tc.parent, apitest.CiRunCompletedAt)
				}
				if tc.fork != "" {
					rig.Ci.Webhook(parentCIFork, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", tc.fork, apitest.CiRunCompletedAt)
				}
				rig.Owe(t, rig.Issue)
				testserver.SettleOwed(t, rig)
				wantAtParentHead(t, tc.name, rig, route, "k3", tc.want)
			})
		}
	}
}

// A check whose ci_repo names the parent applies to a parent's pull request's head and reads the
// parent's record; one whose ci_repo names the fork reads the fork's record, though the parent's
// holds a run of the same name; and one that names none reads the parent's.
//
// Mutants: a check's ci_repo matched against the fork alone (k5 applies to no head); every check
// reading the record an unscoped check reads (k6 passes).
func TestACIRepoCheckAtAParentPullRequestsHeadReadsThatRepositorysRecord(t *testing.T) {
	t.Parallel()
	ciCheck := apitest.CiCheckOrdinary + ` ci_check="` + apitest.CheckStatesJob + `"`
	rig, route := parentCIRig(t, apitest.CheckStatesBlock("k3", ciCheck, "CI builds the server at the head.")+"\n"+
		apitest.CheckStatesBlock("k5", ciCheck+` ci_repo="`+parentCIParent+`"`, "CI builds the server in the parent.")+"\n"+
		apitest.CheckStatesBlock("k6", ciCheck+` ci_repo="`+parentCIFork+`"`, "CI builds the server in the fork."))
	rig.Ci.Webhook(parentCIParent, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	rig.Ci.Webhook(parentCIFork, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "failure", apitest.CiRunCompletedAt)
	rig.Owe(t, rig.Issue)
	testserver.SettleOwed(t, rig)
	wantAtParentHead(t, "ci_repo the parent", rig, route, "k5", parentCIPass)
	wantAtParentHead(t, "ci_repo the fork", rig, route, "k6", parentCIFail)
	wantAtParentHead(t, "no ci_repo", rig, route, "k3", parentCIPass)
}
