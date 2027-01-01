//go:build testhooks

package checks_test

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

// renameGuardTaker is GitHub's id of the repository that took acme/widgets after GitHub renamed
// that repository to crossedRenamed.
var renameGuardTaker = apitest.TestRepositoryIDOf("acme/gizmos")

// recordedInTheRenamedRepository stores with each of passes the GitHub id of acme/widgets as the id
// of the repository its record decided, as a record in the renamed repository stores it. A record
// through acme/widgets after another repository took that name stores that repository's id, and its
// pass is not the issue's in a read that crosses names
// (TestACrossedReadTakesAResultAsTheIssuesOwnOnlyWhereItWasRecordedInTheRepository).
func recordedInTheRenamedRepository(t *testing.T, rig *testserver.AfterMergeRig, passes map[string]string) {
	t.Helper()
	for _, pass := range passes {
		apitest.SeedExec(t, rig.Database, "the pass was recorded in the renamed repository",
			`update check_results set commit_repository_id = $2 where id = $1::uuid`, pass, apitest.TestRepositoryIDOf("acme/widgets"))
	}
}

// storeMergeUnderTheNewName stores number, already stored under acme/widgets, under crossedRenamed
// with the ids it holds, as a write after GitHub renamed the repository stores it.
func storeMergeUnderTheNewName(t *testing.T, rig *testserver.AfterMergeRig, number int) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "store the pull request under the renamed repository's new name",
		`update pull_request_heads set repo = $2 where number = $1`, number, crossedRenamed)
}

// A read that crosses names takes a result whose record names no repository as the issue's own only
// where the record holds the repository it was recorded in, by GitHub's id (review round 9, finding
// 1). The issue names acme/widgets, and its only merge, #70, is stored under the new name with the
// repository's id and merged into main at m70. The repository that took acme/widgets imported the
// renamed repository's history, so it holds m70, and a pass recorded through acme/widgets at m70 is
// stored without a repository. That pass is the other repository's, as main reads it: neither check
// may place it at m70 on the renamed repository's main. In the control, GitHub answers acme/widgets
// with the renamed repository, which the pass was recorded in, so the pass stands there.
func TestACrossedReadTakesAResultAsTheIssuesOwnOnlyWhereItWasRecordedInTheRepository(t *testing.T) {
	t.Parallel()
	const m70 = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
	for _, tc := range []struct {
		name   string
		taken  bool
		stands bool
	}{
		{name: "the repository that took the old name holds the merge", taken: true},
		{name: "control: GitHub answers the old name with the renamed repository", stands: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			issue := rig.Issue(t, "Work merged in a repository that GitHub renamed", apitest.AfterMergeChecks)
			rig.Github.Rename("acme/widgets", crossedRenamed)
			if tc.taken {
				rig.Github.ReplaceWithHistory("acme/widgets", "main", renameGuardTaker)
				rig.Github.ReplacementCarry("acme/widgets", "main", m70)
			}
			rig.Github.Carry("main", m70)
			apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, issue, "main", m70)
			storeMergeUnderTheNewName(t, rig, 70)
			passes := map[string]string{
				"k5": rig.Record(t, issue, "k5", "tester", "pass", m70),
				"k6": rig.Record(t, issue, "k6", "tester", "pass", m70),
			}
			for id, pass := range passes {
				if repo := apitest.StoredCommitRepo(t, rig.Database, displaymodel.CheckResult{ID: pass}); repo != nil {
					t.Fatalf("%s's pass through acme/widgets stored the repository %q, want none: this test needs the record to take acme/widgets' answer", id, *repo)
				}
			}
			read := rig.Read(t, issue)
			for _, id := range []string{"k5", "k6"} {
				check := read[id]
				stands := check.Result(t, passes[id]).CommitStands
				if !tc.stands {
					if stands != nil && stands.Answer == "at_basis" || check.PassStands.Answer == "yes" {
						t.Errorf("%s: a pass recorded through the repository that took the old name stands %+v and the check %+v (compared_with %+v), want neither at the renamed repository's merge",
							id, stands, check.PassStands, check.ComparedWith)
					}
					continue
				}
				apitest.WantBases(t, id+" after #70 merged into the renamed repository's main", check, apitest.BranchBasis("main", m70))
				apitest.WantStands(t, id+" at #70's merge", check.PassStands, "yes", "", []string{passes[id]}, m70)
			}
		})
	}
}

// A read that crosses names learns the repository's current name from GitHub's answer now, not from
// an answer the five-minute metadata cache still holds from before the rename (review round 9,
// finding 2). The issue's #70 merged into main at m70 before the rename, and a read of its results
// then cached GitHub's answer for acme/widgets, with the repository's id. After GitHub renamed the
// repository, another repository took acme/widgets with a history of its own, in which taken, on its
// main, holds m70, and #70 is stored under the new name. The passes at taken must not stand: the read
// asks GitHub nothing about branches or commits under acme/widgets, where the other repository
// answers, and the renamed repository's main does not carry taken.
func TestACrossedReadLearnsTheCurrentNameFromGitHubNotFromACachedAnswer(t *testing.T) {
	t.Parallel()
	const (
		m70   = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
		taken = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
	)
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "Work merged before GitHub renamed the repository", apitest.AfterMergeChecks)
	rig.Github.Carry("main", m70)
	apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, issue, "main", m70)
	// This read asks GitHub for acme/widgets, and the answer, with the renamed repository's id, is
	// cached for five minutes.
	apitest.WantBases(t, "k5 before the rename", rig.Read(t, issue)["k5"], apitest.BranchBasis("main", m70))
	passes := map[string]string{
		"k5": rig.Record(t, issue, "k5", "tester", "pass", taken),
		"k6": rig.Record(t, issue, "k6", "tester", "pass", taken),
	}
	rig.Github.Rename("acme/widgets", crossedRenamed)
	rig.Github.ReplaceWithHistory("acme/widgets", "main", renameGuardTaker)
	rig.Github.ReplacementCarry("acme/widgets", "main", m70, taken)
	rig.Github.ReplacementHold("acme/widgets", m70, taken)
	storeMergeUnderTheNewName(t, rig, 70)
	oldBefore, newBefore := rig.Github.AsksUnder("acme/widgets"), rig.Github.AsksUnder(crossedRenamed)
	read := rig.Read(t, issue)
	oldAsks, newAsks := rig.Github.AsksUnder("acme/widgets")-oldBefore, rig.Github.AsksUnder(crossedRenamed)-newBefore
	t.Logf("the read after the rename asked GitHub %d times under acme/widgets and %d times under %s", oldAsks, newAsks, crossedRenamed)
	for _, id := range []string{"k5", "k6"} {
		check := read[id]
		if stands := check.Result(t, passes[id]).CommitStands; stands != nil && stands.Answer == "at_basis" || check.PassStands.Answer == "yes" {
			t.Errorf("%s: the pass at a commit only the repository that took the old name carries stands %+v and the check %+v (compared_with %+v), want neither",
				id, stands, check.PassStands, check.ComparedWith)
		}
	}
	if oldAsks != 0 {
		t.Errorf("the read that crosses names asked GitHub %d times under acme/widgets, the name another repository took, want none", oldAsks)
	}
}

// A read that does not cross names takes a joiner under the issue's name as main does (review round
// 9, finding 3). The original repository's attributed #70, with its GitHub id, merged into main at
// m70. After GitHub renamed it, the repository that took acme/widgets merged #80 from head m70 into
// its own main at j80, which holds m70, and stores #80 there with its own id. No row is under the new
// name, so the read does not cross names: as main, it follows #70 through #80 to j80, and neither
// check may place the passes at m70, which precedes j80.
func TestAReadThatDoesNotCrossNamesFollowsAJoinerUnderTheIssuesNameAsMainDoes(t *testing.T) {
	t.Parallel()
	const (
		m70 = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
		j80 = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
	)
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "Work merged before GitHub renamed the repository", apitest.AfterMergeChecks)
	rig.Github.Rename("acme/widgets", crossedRenamed)
	rig.Github.ReplaceWithHistory("acme/widgets", "main", renameGuardTaker)
	rig.Github.ReplacementCarry("acme/widgets", "main", m70, j80)
	rig.Github.ReplacementHold("acme/widgets", m70, j80)
	apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, issue, "main", m70)
	joinedAt := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, delivery.PullRequestHead{
		Repo: "acme/widgets", Number: 80, HeadSHA: m70, HeadRef: "merge-80", BaseRef: "main", State: "merged",
		Title: "Merge #80", URL: "https://github.com/acme/widgets/pull/80", MergedAt: &joinedAt, MergeCommitSHA: j80,
		PullRepositoryID: renameGuardTaker, PullRequestID: apitest.TestPullID(renameGuardTaker, 80),
	}); err != nil {
		t.Fatalf("store the merge of #80: %v", err)
	}
	passes := map[string]string{
		"k5": rig.Record(t, issue, "k5", "tester", "pass", m70),
		"k6": rig.Record(t, issue, "k6", "tester", "pass", m70),
	}
	read := rig.Read(t, issue)
	for _, id := range []string{"k5", "k6"} {
		check := read[id]
		if stands := check.Result(t, passes[id]).CommitStands; stands != nil && stands.Answer == "at_basis" || check.PassStands.Answer == "yes" {
			t.Errorf("%s: the pass at m70 stands %+v and the check %+v (compared_with %+v), want neither: main follows #70 through #80 to j80",
				id, stands, check.PassStands, check.ComparedWith)
			continue
		}
		apitest.WantBases(t, id+" after #80 joined #70's merge", check, apitest.BranchBasis("main", j80))
	}
}
