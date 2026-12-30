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

// TestAResultsReadListsTheOpenParentsRepositoryNotAMergedForksAtItsCommit: the parent's pull
// request acme-upstream/widgets#70, keyed under the installed parent with the fork as its head's
// repository, is open at H1, and the fork's own pull request acme/widgets#71 is merged at the same
// commit; both are credited to the issue. The results read's subject is the open parent row, whose
// ordinary CI repository is the parent, so it lists the parent's check runs once and the fork's
// never, as main lists only the open subject's repository. The merged fork row reads its stored
// record.
//
// Mutant: a subject commit lists its commit repository's record where that record is ordinary, so
// the read lists the fork's check runs and not the parent's.
func TestAResultsReadListsTheOpenParentsRepositoryNotAMergedForksAtItsCommit(t *testing.T) {
	t.Parallel()
	check := apitest.CheckStatesBlock("un", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs where GitHub runs it.")
	r, github := newPreSwitchParentRig(t, check, true, map[string][]map[string]any{
		matrixFork:   {apitest.CompletedRun(902, apitest.CheckStatesJob, "success")},
		matrixParent: {apitest.CompletedRun(901, apitest.CheckStatesJob, "success")},
	})
	testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, matrixFork)
	apitest.WriteHead(t, r.Database, matrixParent, 70, apitest.EachHeadH1, "open", r.Issue)
	apitest.WriteHead(t, r.Database, matrixFork, 71, apitest.EachHeadH1, "merged", r.Issue)
	r.Exec(t, `update pull_request_heads set head_repo = $2, head_repo_id = $3, issue_key = $4 where repo = $1 and number = 70`,
		matrixParent, matrixFork, apitest.TestRepositoryIDOf(matrixFork), r.Issue)
	r.Listener.Webhook("acme", "widgets", 71, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "success", apitest.CiRunCompletedAt)
	r.Listener.Webhook("acme-upstream", "widgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	assertCreditedAtH1(t, r, 2)

	_, made := preSwitchRouteRead(t, r, github)

	assertPreSwitchListing(t, made, matrixParent)
}

// TestAResultsReadListsBothRepositoriesOfTwoOpenPullRequestsAtOneCommit: the parent's pull request
// acme-upstream/widgets#70, keyed under the installed parent with the fork as its head's
// repository, and the fork's own pull request acme/widgets#71 are both open at H1 and credited to
// the issue. Main decides the check at each open row and lists each row's repository, so the read
// lists the parent's check runs once and the fork's once, though the two rows share one subject
// head at the fork's commit.
//
// Mutant: one listing per subject commit, so the read lists only one of the two repositories.
func TestAResultsReadListsBothRepositoriesOfTwoOpenPullRequestsAtOneCommit(t *testing.T) {
	t.Parallel()
	check := apitest.CheckStatesBlock("un", apitest.CiCheckOrdinary+` ci_check="`+apitest.CheckStatesJob+`"`, "The unit job runs where GitHub runs it.")
	r, github := newPreSwitchParentRig(t, check, true, map[string][]map[string]any{
		matrixFork:   {apitest.CompletedRun(902, apitest.CheckStatesJob, "success")},
		matrixParent: {apitest.CompletedRun(901, apitest.CheckStatesJob, "success")},
	})
	testserver.SetDefaultRepository(t, r.Handler, apitest.CiJobProject, matrixFork)
	apitest.WriteHead(t, r.Database, matrixParent, 70, apitest.EachHeadH1, "open", r.Issue)
	apitest.WriteHead(t, r.Database, matrixFork, 71, apitest.EachHeadH1, "open", r.Issue)
	r.Exec(t, `update pull_request_heads set head_repo = $2, head_repo_id = $3, issue_key = $4 where repo = $1 and number = 70`,
		matrixParent, matrixFork, apitest.TestRepositoryIDOf(matrixFork), r.Issue)
	r.Listener.Webhook("acme", "widgets", 71, apitest.EachHeadH1, apitest.CheckStatesJob, 902, "completed", "success", apitest.CiRunCompletedAt)
	r.Listener.Webhook("acme-upstream", "widgets", 70, apitest.EachHeadH1, apitest.CheckStatesJob, 901, "completed", "success", apitest.CiRunCompletedAt)
	assertCreditedAtH1(t, r, 2)

	_, made := preSwitchRouteRead(t, r, github)

	for _, repo := range []string{matrixFork, matrixParent} {
		if got := githubRequestsTo(made, "/repos/"+repo+"/commits/"+apitest.EachHeadH1+"/check-runs"); got != 1 {
			t.Errorf("the results read listed %s's check runs in %d requests, want 1, as main lists each open row's repository", repo, got)
		}
	}
}

// assertCreditedAtH1 is a control: want rows at H1 are credited to r's issue.
func assertCreditedAtH1(t *testing.T, r *parentMatrixRig, want int) {
	t.Helper()
	var credited int
	if err := r.Database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_heads where issue_key = $1 and head_sha = $2`,
		r.Issue, apitest.EachHeadH1).Scan(&credited); err != nil || credited != want {
		t.Fatalf("control: %d rows at H1 are credited to %s (%v), want %d", credited, r.Issue, err, want)
	}
}
