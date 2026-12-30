//go:build testhooks

package checks_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestAResultsReadListsOnlyTheSubjectsRepository: the fork's own pull request acme/widgets#70 is
// open at H1, and the parent's pull request acme-upstream/widgets#70, keyed under the parent with
// the fork as its head's repository, is merged at the same commit; both are credited to the issue.
// The results read's subject is the open head alone, so it lists the fork's check runs once and
// the parent's never, as main lists only the subject heads. The merged parent row reads its stored
// record.
//
// Mutant: every ordinary record lists GitHub, so the read also lists the parent's check runs.
func TestAResultsReadListsOnlyTheSubjectsRepository(t *testing.T) {
	t.Parallel()
	check := apitest.CheckStatesBlock("un", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs where GitHub runs it.")
	r, github := newPreSwitchParentRig(t, check, true, map[string][]map[string]any{
		matrixFork:   {apitest.CompletedRun(902, apitest.CheckStatesJob, "success")},
		matrixParent: {apitest.CompletedRun(901, apitest.CheckStatesJob, "success")},
	})
	testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, matrixFork)
	apitest.WriteHead(t, r.Database, matrixFork, 70, apitest.EachHeadH1, "open", r.Issue)
	apitest.WriteHead(t, r.Database, matrixParent, 70, apitest.EachHeadH1, "merged", r.Issue)
	r.Exec(t, `update pull_request_heads set head_repo = $2, head_repo_id = $3, issue_key = $4 where repo = $1 and number = 70`,
		matrixParent, matrixFork, apitest.TestRepositoryIDOf(matrixFork), r.Issue)
	r.Listener.Webhook("acme", "widgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "success", apitest.CiRunCompletedAt)
	r.Listener.Webhook("acme-upstream", "widgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	var credited int
	if err := r.Database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_heads where number = 70 and issue_key = $1 and head_sha = $2`,
		r.Issue, apitest.EachHeadH1).Scan(&credited); err != nil || credited != 2 {
		t.Fatalf("control: %d rows of #70 at H1 are credited to %s (%v), want the fork's and the parent's", credited, r.Issue, err)
	}

	_, made := preSwitchRouteRead(t, r, github)

	assertPreSwitchListing(t, made, matrixFork)
}
