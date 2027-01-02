//go:build testhooks

package checks_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestBranchlessCheckKeepsItsMergedSubjectWhenANamedBranchMergesLast(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCheckStatesRig(t, apitest.CiCheckBlock("part", `branches="`+partRef+`"`)+"\n"+apitest.CiCheckBlock("whole", ""))
	heads := apitest.HeadRuleRig{Database: rig.Database, Issue: rig.Issue}
	writeBranchCheckHead(t, heads, 1, partRef, ciJobCommit, nil)
	writeBranchCheckHead(t, heads, 2, wholeIssueRef, ciJobHead, nil)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "part", "tester", "pass", ciJobCommit)
	testserver.EachHeadResult(t, rig.Handler, rig.Issue, "whole", "tester", "pass", ciJobHead)

	wholeMerged, partMerged := apitest.FormerSecond(0), apitest.FormerSecond(1)
	writeBranchCheckHead(t, heads, 2, wholeIssueRef, finalHead, &wholeMerged)
	writeBranchCheckHead(t, heads, 1, partRef, ciJobCommit, &partMerged)

	read := apitest.ReadResults(t, rig.Handler, rig.Issue)
	requireBranchCheck(t, "named branch merged last", apitest.CheckOf(t, read, "part"), []string{ciJobCommit}, []string{ciJobCommit}, "yes", "")
	whole := apitest.CheckOf(t, read, "whole")
	subjects := whole.PassStands.Subjects
	if len(whole.ComparedWith) != 1 || whole.ComparedWith[0].Commit != finalHead ||
		len(subjects) != 1 || subjects[0].Basis.Commit != finalHead || !subjects[0].Basis.Merged ||
		subjects[0].Basis.PullRequest == nil || *subjects[0].Basis.PullRequest != 2 {
		t.Fatalf("branchless check after the named branch merged last: compared with %+v, subjects %+v, want only merged pull request #2 at %s", whole.ComparedWith, subjects, finalHead)
	}
	if len(whole.Results) != 1 || whole.Results[0].CommitSHA != ciJobHead ||
		subjects[0].Answer != model.PassStandsNo || subjects[0].Reason != model.PassSubjectReasonNoResult {
		t.Fatalf("branchless check at the final head has results %+v and subject %+v, want the earlier pass at %s and no result at %s", whole.Results, subjects[0], ciJobHead, finalHead)
	}
}
