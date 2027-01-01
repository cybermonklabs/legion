//go:build testhooks

package checks_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const crossedRenamed = "acme/widgets-renamed"

// crossedIssue makes an issue whose verification holds the after_merge and default_branch checks in
// the project's default repository repo, and stores for repo the GitHub id of acme/widgets, as the
// project recorded it before GitHub renamed that repository.
func crossedIssue(t *testing.T, rig *testserver.AfterMergeRig, repo, title string) string {
	t.Helper()
	issue := testserver.IssueInRepository(t, rig.Handler, apitest.AfterMergeProject, repo, title).Key
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue, "verification.md", apitest.AfterMergeChecks)
	apitest.SeedExec(t, rig.Database, "store the GitHub id the project recorded before the rename",
		`update project_repository_ids set repository_id = $2 where repo = $1`, repo, apitest.TestRepositoryIDOf("acme/widgets"))
	return issue
}

// A read that crosses names asks GitHub under the name GitHub gives the repository now, whatever name
// its rows hold. The issue's #70 is stored under acme/widgets with the repository's GitHub id and
// merged into main through #80, stored under the new name with the id, which merged through #90,
// stored under acme/widgets with the id: the walk that reads #70 takes #90's merge and keeps no row
// under the new name. The passes were recorded in the renamed repository before another repository
// took acme/widgets, and that repository's main lacks #90's merge. Where the issue names the new
// name, GitHub gives the new name, and both checks stand at #90's merge. Where the issue names
// acme/widgets, GitHub answers that name with the other repository, and no row the read took holds
// another name, so the read cannot learn the name GitHub gives the renamed repository and both checks
// answer unknown: neither compares with the other repository's main. The close then stays refused,
// as on main (review round 9, finding 4, a known limit of this read).
func TestACrossedReadAsksUnderTheNameGitHubGivesTheRepositoryNow(t *testing.T) {
	t.Parallel()
	const (
		m70    = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
		m80    = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
		m90    = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
		onMain = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
	)
	for _, tc := range []struct {
		name, issueRepo string
		stands          bool
	}{
		{name: "the issue names the new name", issueRepo: crossedRenamed, stands: true},
		{name: "the issue names the name another repository took", issueRepo: "acme/widgets"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			rig.Github.Rename("acme/widgets", crossedRenamed)
			issue := crossedIssue(t, rig, tc.issueRepo, "Work merged through a pull request under the new name")
			rig.Github.Carry("main", m90, onMain)
			rig.Github.Hold(m90, onMain)
			passes := map[string]string{
				"k5": rig.Record(t, issue, "k5", "tester", "pass", onMain),
				"k6": rig.Record(t, issue, "k6", "tester", "pass", onMain),
			}
			rig.Github.Replace("acme/widgets", "main", apitest.TestRepositoryIDOf("acme/gizmos"))
			apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, issue, "main", m70)
			for k, joiner := range []struct {
				number      int
				head, merge string
			}{{80, m70, m80}, {90, m80, m90}} {
				mergedAt := time.Date(2026, 11, 21+k, 12, 0, 0, 0, time.UTC)
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
					Repo: "acme/widgets", Number: joiner.number, HeadSHA: joiner.head, HeadRef: fmt.Sprintf("merge-%d", joiner.number),
					BaseRef: "main", State: "merged", Title: fmt.Sprintf("Merge #%d", joiner.number),
					URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", joiner.number), MergedAt: &mergedAt, MergeCommitSHA: joiner.merge,
				})); err != nil {
					t.Fatalf("store the merge of #%d: %v", joiner.number, err)
				}
			}
			apitest.SeedExec(t, rig.Database, "store #80 under the new name",
				`update pull_request_heads set repo = $2 where number = $1`, 80, crossedRenamed)
			read := rig.Read(t, issue)
			for _, id := range []string{"k5", "k6"} {
				check := read[id]
				if tc.stands {
					apitest.WantBases(t, id+" after #90 merged #70's work into main", check, apitest.BranchBasis("main", m90))
					apitest.WantStands(t, id+" at a commit of main that holds #90's merge", check.PassStands, "yes", "", []string{passes[id]}, onMain)
					continue
				}
				if stands := check.Result(t, passes[id]).CommitStands; stands == nil || stands.Answer != "unknown" || stands.Reason != "repository_unreadable" ||
					check.PassStands.Answer != "unknown" {
					t.Errorf("%s where GitHub gives the renamed repository under no name the read can ask: the pass stands %+v and the check %+v (compared_with %+v), want unknown for repository_unreadable",
						id, stands, check.PassStands, check.ComparedWith)
				}
			}
		})
	}
}

// The recorded base of an after_merge check (#17121) takes a result as the issue's own where the
// named-branch read does. The issue names acme/widgets; its #70 is stored under the new name with the
// repository's GitHub id and merged into maintenance, which nothing landed on main; and the pass at
// #70's merge holds the new name, as a record can store where GitHub holds the commit only there.
// GitHub answers the new name with the repository's id, so the pass is the issue's own and stands at
// #70's merge on maintenance.
func TestARecordedBaseTakesAResultUnderTheNewNameAsTheIssuesOwn(t *testing.T) {
	t.Parallel()
	const (
		branch = "maintenance"
		m70    = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"
	)
	rig := testserver.NewAfterMergeRig(t)
	rig.Github.Rename("acme/widgets", crossedRenamed)
	issue := rig.Issue(t, "Work merged into maintenance of a renamed repository", apitest.AfterMergeChecks)
	apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, issue, branch, m70)
	apitest.SeedExec(t, rig.Database, "store #70 under the new name",
		`update pull_request_heads set repo = $2 where number = $1`, 70, crossedRenamed)
	pass := rig.Record(t, issue, "k5", "tester", "pass", m70)
	apitest.SeedExec(t, rig.Database, "the pass holds the new name",
		`update check_results set commit_repo = $2 where id = $1::uuid`, pass, crossedRenamed)
	for _, read := range []apitest.IssueResults{apitest.ReadResults(t, rig.Handler, issue), testserver.ReadChecksV2(t, rig.Handler, issue)} {
		stands := apitest.StandsAt(t, read, "k5", pass, "the pass at #70's merge that holds the new name", model.CommitAtBasis, false)
		if stands.Basis == nil || stands.Basis.Branch != branch || stands.Basis.MergeCommit != m70 || stands.Repo != "" {
			t.Fatalf("the pass at #70's merge that holds the new name stands %+v, want at_basis on the issue's own %s at %s", stands, branch, m70)
		}
	}
}

// A read that crosses names asks GitHub about the repository's branches, commits and pull requests
// under no name but the one GitHub gives the repository now, even for a row stored under the old
// name: the issue names acme/widgets, its #70 is stored under the new name and merged into an
// integration branch, and #5, stored under acme/widgets with the repository's id, landed that branch
// on main with a merge commit Dispatch has not stored, so the read refreshes #5 from GitHub. In the
// control, GitHub never renamed the repository and both rows are under acme/widgets: the same read
// asks there, so the count sees an ask under acme/widgets where one is made.
func TestACrossedReadAsksGitHubUnderNoOldName(t *testing.T) {
	t.Parallel()
	const (
		integration = "legion/ACME-0"
		m1          = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
		m2          = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
		f5          = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
		onMain      = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3"
	)
	for _, tc := range []struct {
		name    string
		renamed bool
	}{
		{name: "the read crosses names", renamed: true},
		{name: "control: no rename", renamed: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewAfterMergeRig(t)
			if tc.renamed {
				rig.Github.Rename("acme/widgets", crossedRenamed)
			}
			issue := rig.Issue(t, "Work on an integration branch", apitest.AfterMergeChecks)
			rig.Github.Carry(integration, m1, f5)
			rig.Github.Carry("main", m2, onMain)
			rig.Github.Hold(m1, f5, m2, onMain)
			rig.Github.Hold(m2, onMain)
			apitest.WriteKnownMergeOnBase(t, rig.Database, "acme/widgets", 70, afterMergeH1, issue, integration, m1)
			landedAt := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
			if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
				Repo: "acme/widgets", Number: 5, HeadSHA: f5, HeadRef: integration, BaseRef: "main", State: "merged",
				Title: "Land the integration branch", URL: "https://github.com/acme/widgets/pull/5", MergedAt: &landedAt,
				MergeCommitSHA: m2,
			})); err != nil {
				t.Fatalf("store the merge of #5: %v", err)
			}
			if tc.renamed {
				apitest.SeedExec(t, rig.Database, "store the issue's merge under the new name",
					`update pull_request_heads set repo = $2 where number = $1`, 70, crossedRenamed)
			}
			passes := map[string]string{
				"k5": rig.Record(t, issue, "k5", "tester", "pass", onMain),
				"k6": rig.Record(t, issue, "k6", "tester", "pass", onMain),
			}
			apitest.SeedExec(t, rig.Database, "clear #5's merge commit, so the read refreshes it",
				`update pull_request_heads set merge_commit_sha = '' where number = $1`, 5)
			answer := apitest.AfterMergePull(issue, 5, f5, integration, "main", m2, "2026-11-21T12:00:00Z")
			answer["title"] = "Land the integration branch"
			rig.Github.SetPull(5, answer, 0)
			oldBefore, newBefore, pullBefore := rig.Github.AsksUnder("acme/widgets"), rig.Github.AsksUnder(crossedRenamed), rig.Github.PullReadsOf(5)
			read := rig.Read(t, issue)
			oldAsks, newAsks := rig.Github.AsksUnder("acme/widgets")-oldBefore, rig.Github.AsksUnder(crossedRenamed)-newBefore
			t.Logf("the read asked GitHub %d times under acme/widgets and %d times under %s, %d of them for #5", oldAsks, newAsks, crossedRenamed, rig.Github.PullReadsOf(5)-pullBefore)
			if rig.Github.PullReadsOf(5) == pullBefore {
				t.Fatalf("the read did not refresh #5, so it cannot show under which name it asks for a pull request")
			}
			for _, id := range []string{"k5", "k6"} {
				check := read[id]
				apitest.WantBases(t, id+" after #5 landed the integration branch", check, apitest.BranchBasis("main", m2))
				apitest.WantStands(t, id+" at a commit of main that holds #5's merge", check.PassStands, "yes", "", []string{passes[id]}, onMain)
			}
			if !tc.renamed {
				if oldAsks == 0 {
					t.Fatalf("the read that does not cross names asked GitHub nothing under acme/widgets: the count cannot see an ask under the old name")
				}
				return
			}
			if oldAsks != 0 || newAsks == 0 {
				t.Fatalf("the read that crosses names asked GitHub %d times under acme/widgets and %d times under %s, want none under the old name and some under the new one",
					oldAsks, newAsks, crossedRenamed)
			}
		})
	}
}
