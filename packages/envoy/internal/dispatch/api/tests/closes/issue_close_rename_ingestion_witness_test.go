//go:build testhooks

package closes_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestIndependentVerifiedCloseFollowsARenamedPullWithItsOldOpenObservation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		otherOpen bool
	}{
		{name: "one pull under two names"},
		{name: "the issue also has a different open pull", otherOpen: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			originalRepo, originalPull := apitest.TestPullIDs(apitest.CloseRepo, inclusionPull)
			rig := newInclusionCloseRig(t)
			rig.finalizedHead.Store(apitest.NearHeadCommit)
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": rig.Project, "title": "Deliver after a repository rename", "spec": "A spec\n", "force": true}, "alice")
			rig.Issue = apitest.DecodeBody[model.Issue](t, apitest.WantStatus(t, "create the issue", response, http.StatusCreated)).Key
			plan := map[string]any{"tasks": []any{apitest.CloseTask(inclusionTask, map[string]any{"merges": true})}}
			apitest.WantStatus(t, "register the task plan", rig.PutPlan(t, uuid.NewString(), plan), http.StatusOK)
			apitest.SeedExec(t, rig.Database, "the default branch before and after rename",
				storetest.WindowSeed(`insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at)
				 values ($1, 'main', 'base', '{}', now()), ($2, 'main', 'base', '{}', now())`), apitest.CloseRepo, apitest.InclusionRepo)
			now := time.Now().UTC()
			old := delivery.PullRequestHead{
				Repo: apitest.CloseRepo, Number: inclusionPull, PullRepositoryID: originalRepo, PullRequestID: originalPull,
				HeadSHA: apitest.HeadCommit, HeadRef: "topic", BaseRef: "main", State: "open", Title: rig.Issue + ": the work",
				VerifiedHeadRepository: apitest.CloseRepo,
				IssueKey:               &rig.Issue, AttributionSource: "title", AttributionComplete: true,
				EventAt: &now, CheckedAt: &now, URL: fmt.Sprintf("https://github.com/%s/pull/%d", apitest.CloseRepo, inclusionPull),
			}
			write := func(head delivery.PullRequestHead) {
				t.Helper()
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, api.ServerDepsForTest(rig.Served).Events, head); err != nil {
					t.Fatalf("observe %s#%d in state %s: %v", head.Repo, head.Number, head.State, err)
				}
			}
			write(old)
			work := testserver.TaskSettlementFixture{
				TaskWorkflowRig: testserver.TaskWorkflowRig{RouteTour: rig.RouteTour, Issue: apitest.TourIssue{Key: rig.Issue}, Daemon: rig.Daemon},
				Team:            uuid.NewString(),
			}
			attempt := work.Take(t, inclusionTask, work.Team)
			worker := work.Worker(t, "session-0123456789abcdef")
			receipt := work.ReportFor(t, attempt, work.Confirm(t, attempt, work.Team, worker), worker, report.Facts{
				Summary: "Finished the work in the original repository", Commit: apitest.HeadCommit, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: apitest.CloseRepo, Number: inclusionPull, RepositoryID: originalRepo, PullID: originalPull},
			})
			var repoID, pullID int64
			var checked bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id, pull_identity_checked
				from workflow_run_reports where id = $1`, receipt.ID).Scan(&repoID, &pullID, &checked); err != nil ||
				repoID != originalRepo || pullID != originalPull || !checked {
				t.Fatalf("the accepted report binds (%d,%d), checked=%t, want (%d,%d) checked: %v",
					repoID, pullID, checked, originalRepo, originalPull, err)
			}
			testserver.SetDefaultRepository(t, rig.Handler, rig.Project, apitest.InclusionRepo)
			mergedAt := now.Add(time.Second)
			finalized := old
			finalized.Repo, finalized.State, finalized.HeadSHA = apitest.InclusionRepo, "merged", apitest.NearHeadCommit
			finalized.VerifiedHeadRepository = apitest.InclusionRepo
			finalized.MergeCommitSHA, finalized.MergedAt, finalized.EventAt, finalized.CheckedAt = apitest.MergeCommit, &mergedAt, &mergedAt, &mergedAt
			finalized.URL = fmt.Sprintf("https://github.com/%s/pull/%d", apitest.InclusionRepo, inclusionPull)
			write(finalized)
			if tc.otherOpen {
				other := old
				other.Repo, other.Number, other.PullRequestID = apitest.InclusionRepo, inclusionPull+1, apitest.TestPullID(originalRepo, inclusionPull+1)
				other.VerifiedHeadRepository = apitest.InclusionRepo
				other.URL = fmt.Sprintf("https://github.com/%s/pull/%d", apitest.InclusionRepo, other.Number)
				write(other)
				var owner, state string
				var complete bool
				var repoID, pullID int64
				err := rig.Database.Pool.QueryRow(t.Context(), `
					select coalesce(issue_key, ''), state, attribution_complete,
					       coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
					from pull_request_heads where repo = $1 and number = $2
				`, other.Repo, other.Number).Scan(&owner, &state, &complete, &repoID, &pullID)
				if err != nil || owner != rig.Issue || state != "open" || !complete ||
					repoID != originalRepo || pullID != other.PullRequestID {
					t.Fatalf("normal intake stored %s#%d for %q, state=%s complete=%t identity=(%d,%d), want %s open with identity (%d,%d): %v",
						other.Repo, other.Number, owner, state, complete, repoID, pullID, rig.Issue, originalRepo, other.PullRequestID, err)
				}
			}
			var oldRows, finalizedRows int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) filter (where repo = $1 and state = 'open'),
				count(*) filter (where repo = $2 and state = 'merged') from pull_request_heads
				where issue_key = $3 and pull_repository_id = $4 and pull_request_id = $5`,
				apitest.CloseRepo, apitest.InclusionRepo, rig.Issue, originalRepo, originalPull).Scan(&oldRows, &finalizedRows); err != nil ||
				oldRows != 1 || finalizedRows != 1 {
				t.Fatalf("normal intake left %d old open and %d renamed finalized rows: %v", oldRows, finalizedRows, err)
			}
			var finalization model.PullRequestFinalizedEventPayload
			if err := rig.Database.Pool.QueryRow(t.Context(), `select payload from events where issue_key = $1 and type = $2
				and payload->>'repository' = $3 and payload->>'state' = 'merged'`,
				rig.Issue, delivery.FinalizedEventType, apitest.InclusionRepo).Scan(&finalization); err != nil ||
				!finalization.Protected || finalization.Number != inclusionPull ||
				finalization.Head != apitest.NearHeadCommit || finalization.Merge != apitest.MergeCommit || finalization.Base != "main" {
				t.Fatalf("renamed pull finalization = %+v, want the exact protected merge: %v", finalization, err)
			}
			response = rig.requestClose(t)
			testserver.NewTourContract(t).HoldStatusOrDefault(t, testserver.TableRoute(t, "POST /api/v2/issues/{key}/close"), response)
			t.Logf("old open rows %d; renamed finalized rows %d; HTTP %d; GitHub comparisons %d", oldRows, finalizedRows, response.Code, rig.compares.Load())
			rig.requireDelivered(t, attempt, true)
			rig.requireCompares(t, 1)
			if tc.otherOpen {
				testserver.WantCloseRefused(t, response, apicode.ClosePullRequestOpen, fmt.Sprintf("%s#%d", apitest.InclusionRepo, inclusionPull+1))
				return
			}
			testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
		})
	}
}

// A pass at the protected merge of a repository that GitHub renamed stands on its after_merge and
// default_branch checks, and the verified close goes through, under either name its result row
// holds: the merged pull request is stored under the new name with the GitHub repository id that the
// project recorded for the old one, and a rename keeps the id. Where a merge under the old name holds
// the id of a repository that later took that name, and no row is under another name, the read does
// not cross names and takes the merge by its name, as main does, so the pass at it stands there too
// (telling the two repositories apart by id there is INFRA-10485's).
func TestAPassAtTheMergeOfARenamedRepositoryLetsTheVerifiedCloseThrough(t *testing.T) {
	t.Parallel()
	const renamed = "acme/widgets-renamed"
	for _, tc := range []struct {
		name, project, stored string
		reused                bool
	}{
		{name: "the result row holds the new name", project: "RNAFN", stored: renamed},
		{name: "the result row holds the old name", project: "RNAFO", stored: apitest.CloseRepo},
		{name: "another repository took the old name", project: "RNAFR", reused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var identity testserver.RepositoryIdentity
			if !tc.reused {
				identity = testserver.RenamedRepository(apitest.CloseRepo, renamed)
			}
			rig := testserver.NewCloseRigServingAs(t, tc.project, map[string]string{renamed: "main"}, identity)
			rig.ApproveVerification(t, apitest.AfterMergeChecks)
			rig.ProtectedMerge(t, 70)
			if tc.reused {
				reusedID := apitest.TestRepositoryIDOf("acme/gizmos")
				apitest.SeedExec(t, rig.Database, "store the merge with the GitHub id of the repository that took the old name",
					`update pull_request_heads set pull_repository_id = $3, pull_request_id = $4 where repo = $1 and number = $2`,
					apitest.CloseRepo, 70, reusedID, apitest.TestPullID(reusedID, 70))
			} else {
				apitest.SeedExec(t, rig.Database, "store the merged pull under the renamed repository's new name",
					`update pull_request_heads set repo = $3 where repo = $1 and number = $2`, apitest.CloseRepo, 70, renamed)
				apitest.SeedExec(t, rig.Database, "the default branch of the new name",
					storetest.WindowSeed(`insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at)
					values ($1, 'main', 'base', '{}', now())`), renamed)
				apitest.VerifyFixturePullRepository(t, rig.Database, renamed, 70)
			}
			checks := []string{"k5", "k6"}
			for _, check := range checks {
				result := testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", apitest.MergeCommit)
				if tc.stored != "" {
					apitest.SeedExec(t, rig.Database, "the repository name the result row holds",
						`update check_results set commit_repo = $2 where id = $1::uuid`, result, tc.stored)
				}
			}
			read := apitest.ReadResults(t, rig.Handler, rig.Issue)
			for _, check := range checks {
				stands := apitest.CheckOf(t, read, check).PassStands
				if tc.reused && stands.Answer != model.PassStandsYes {
					t.Errorf("%s: the pass at the merge under the old name, which a read that does not cross names takes by its name as main does, stands %+v, want yes", check, stands)
				}
				if !tc.reused && stands.Answer != model.PassStandsYes {
					t.Errorf("%s: the pass at the protected merge of the renamed repository stands %+v, want yes", check, stands)
				}
			}
			if t.Failed() || tc.reused {
				return
			}
			response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
			testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
			if state := rig.CloseState(t, rig.Daemon); state.State != "closed" || state.Disposition == nil ||
				*state.Disposition != "verified" || rig.Events(t, "issue.closed") != 1 {
				t.Fatalf("the standing passes did not verify the close once: %+v", state)
			}
		})
	}
}

// After a rename, the read asks GitHub about the issue's repository under the name GitHub gives it
// now, not the old one: a repository that later took the old name answers for itself, with its own
// GitHub id, and the new name answers with the renamed repository's. A commit on the old name's
// default branch that it says holds the renamed repository's merge does not let a pass at that
// commit stand, and its own default branch does not hide the renamed repository's merge on main.
func TestARepositoryThatTookTheOldNameDoesNotAnswerForTheRenamedOne(t *testing.T) {
	t.Parallel()
	const (
		renamed   = "acme/widgets-renamed"
		elsewhere = "9999999999999999999999999999999999999999"
	)
	for _, tc := range []struct {
		name, project, oldNameBranch, commit string
		stands                               bool
	}{
		{name: "it says a commit of its main holds the merge", project: "RNAFT", oldNameBranch: "main", commit: elsewhere},
		{name: "its default branch is another", project: "RNAFD", oldNameBranch: "trunk", commit: apitest.MergeCommit, stands: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			took := apitest.TestRepositoryIDOf("acme/gizmos")
			rig := testserver.NewCloseRigServingAs(t, tc.project, map[string]string{apitest.CloseRepo: tc.oldNameBranch, renamed: "main"},
				func(name string) (string, int64) {
					switch strings.ToLower(name) {
					case apitest.CloseRepo:
						return apitest.CloseRepo, took
					case renamed:
						return renamed, apitest.TestRepositoryIDOf(apitest.CloseRepo)
					}
					return name, apitest.TestRepositoryIDOf(name)
				})
			// The project recorded the renamed repository's GitHub id when the issue was made, before
			// the rename, and keeps it.
			apitest.SeedExec(t, rig.Database, "store the GitHub id the project recorded before the rename",
				`update project_repository_ids set repository_id = $2 where repo = $1`, apitest.CloseRepo, apitest.TestRepositoryIDOf(apitest.CloseRepo))
			rig.ApproveVerification(t, apitest.AfterMergeChecks)
			rig.ProtectedMerge(t, 70)
			apitest.SeedExec(t, rig.Database, "store the merged pull under the renamed repository's new name",
				`update pull_request_heads set repo = $3 where repo = $1 and number = $2`, apitest.CloseRepo, 70, renamed)
			apitest.SeedExec(t, rig.Database, "the default branch of the new name",
				storetest.WindowSeed(`insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at)
				values ($1, 'main', 'base', '{}', now())`), renamed)
			apitest.VerifyFixturePullRepository(t, rig.Database, renamed, 70)
			if !tc.stands {
				apitest.SeedExec(t, rig.Database, "the repository that took the old name carries a commit on its main",
					`insert into branch_commits (repo, branch, sha, on_branch, checked_at) values ($1, 'main', $2, true, now())`,
					apitest.CloseRepo, tc.commit)
				apitest.SeedExec(t, rig.Database, "and says that the commit holds the renamed repository's merge",
					`insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now())`,
					apitest.CloseRepo, tc.commit, apitest.MergeCommit)
			}
			checks := []string{"k5", "k6"}
			for _, check := range checks {
				result := testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", tc.commit)
				if tc.stands {
					// The pass was recorded in the renamed repository. A record through the old name
					// after another repository took it stores that repository's id, and its pass is not
					// the issue's in a read that crosses names.
					apitest.SeedExec(t, rig.Database, "the pass was recorded in the renamed repository",
						`update check_results set commit_repository_id = $2 where id = $1::uuid`, result, apitest.TestRepositoryIDOf(apitest.CloseRepo))
				}
			}
			read := apitest.ReadResults(t, rig.Handler, rig.Issue)
			want := model.PassStandsNo
			if tc.stands {
				want = model.PassStandsYes
			}
			for _, check := range checks {
				if stands := apitest.CheckOf(t, read, check).PassStands; stands.Answer != want {
					t.Errorf("%s: the pass at %.7s stands %+v, want %s", check, tc.commit, stands, want)
				}
			}
			if t.Failed() {
				t.FailNow()
			}
			response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
			if tc.stands {
				testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
				return
			}
			testserver.WantCloseRefused(t, response, apicode.CloseCheckPending, checks...)
			if state := rig.CloseState(t, rig.Daemon); state.State != "open" || rig.Events(t, "issue.closed") != 0 {
				t.Fatalf("a pass at a commit of the repository that took the old name let the issue close: %+v", state)
			}
		})
	}
}

// Where a merged pull request's row holds no GitHub repository id, as a row written before Dispatch
// kept ids does, the names decide (mergedIn): the row under the issue's repository name counts as
// the issue's merge, whichever repository wrote it, so a pass at its merge stands.
func TestAMergeRowWithoutAGitHubIDCountsByItsName(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCloseRig(t, "RNAFU")
	rig.ApproveVerification(t, apitest.AfterMergeChecks)
	rig.ProtectedMerge(t, 70)
	apitest.SeedExec(t, rig.Database, "a merge row that holds no GitHub ids",
		`update pull_request_heads set pull_repository_id = null, pull_request_id = null where repo = $1 and number = $2`,
		apitest.CloseRepo, 70)
	checks := []string{"k5", "k6"}
	for _, check := range checks {
		testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, check, "tester", "pass", apitest.MergeCommit)
	}
	read := apitest.ReadResults(t, rig.Handler, rig.Issue)
	for _, check := range checks {
		if stands := apitest.CheckOf(t, read, check).PassStands; stands.Answer != model.PassStandsYes {
			t.Errorf("%s: the pass at the merge of a row with no GitHub id stands %+v, want yes", check, stands)
		}
	}
}

// A child whose work its parent delivers counts the parent's protected merge in a repository that
// GitHub renamed: the parent's pull requests, its report and the child's placement name the new name
// with the GitHub repository id that the project recorded for the old one, which a rename keeps. The
// parent's merge under the new name makes the read cross names, and such a read takes a child's
// placement only by GitHub's id: a placement under the old name with no id may be work of a
// repository that later took the old name, so it gets no credit from the parent's merge.
func TestAVerifiedChildCloseUsesItsParentsMergeInARenamedRepository(t *testing.T) {
	t.Parallel()
	const (
		renamed                        = "acme/widgets-renamed"
		childCommit                    = "8888888888888888888888888888888888888888"
		intermediatePull, terminalPull = 70, 72
	)
	repositoryID := apitest.TestRepositoryIDOf(apitest.CloseRepo)
	for _, tc := range []struct {
		name, project string
		placement     report.Placement
		credited      bool
	}{
		{name: "the placement names the new name with the repository's id", project: "RNACH",
			placement: report.Placement{Repository: renamed, Revision: childCommit, RepositoryID: repositoryID}, credited: true},
		{name: "the placement names the old name with no id", project: "RNACO",
			placement: report.Placement{Repository: apitest.CloseRepo, Revision: childCommit}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			child := testserver.NewCloseRigServingAs(t, tc.project, map[string]string{renamed: "main"}, testserver.RenamedRepository(apitest.CloseRepo, renamed))
			parent := child
			parent.Issue = apitest.IssueOfProject(t, child.Handler, child.Project, "The parent delivering the child's work", apitest.CloseDocumentCheck)
			terminalIssue := apitest.IssueOfProject(t, child.Handler, child.Project, "The issue owning the protected pull", apitest.CloseDocumentCheck)
			apitest.WantStatus(t, "attach the child", apitest.DispatchRequest(t, child.Handler, http.MethodPatch, "/api/v1/issues/"+child.Issue,
				map[string]string{"parent": parent.Issue}, "alice"), http.StatusOK)
			apitest.PublishGatedSteps(t, child.Handler, child.Project, []string{model.GatedStepCriteria})
			child.ApproveVerification(t, ":::check{#d1 when=\"after_merge\"}\nThe protected merge contains the child's work.\n:::\n")
			apitest.WantStatus(t, "select the child's work without a separate pull", child.PutPlan(t, uuid.NewString(), map[string]any{
				"tasks": []any{apitest.CloseTask("work", map[string]any{"merges": false})},
			}), http.StatusOK)
			apitest.WantStatus(t, "select the parent's delegation and delivery", parent.PutPlan(t, uuid.NewString(), map[string]any{
				"tasks": []any{apitest.CloseTask("delegate", map[string]any{"child_issue": child.Issue, "merges": false}), apitest.CloseTask("deliver", map[string]any{"merges": true})},
			}), http.StatusOK)
			apitest.SeedExec(t, child.Database, "the default branch of the new name",
				storetest.WindowSeed(`insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at)
				values ($1, 'main', 'base', '{}', now())`), renamed)

			childAttempt, childReceipt := uuid.NewString(), uuid.NewString()
			child.SeedAttempt(t, "work", childAttempt, childReceipt, "null")
			apitest.SeedExec(t, child.Database, "accept a child result with no pull", `update workflow_run_reports
				set commit_id = $2, task_decision = 'pass', result_pull_request = null, pull_repository_id = null, pull_request_id = null
				where id = $1`, childReceipt, childCommit)
			apitest.SeedExec(t, child.Database, "place the child's work", `update workflow_run_launches
				set placement = $3 where issue_key = $1 and run_id = $2 and launch = 1`, child.Issue, childAttempt, tc.placement)
			deliveryAttempt, deliveryReceipt := uuid.NewString(), uuid.NewString()
			parent.SeedAttempt(t, "deliver", deliveryAttempt, deliveryReceipt, fmt.Sprintf(`{"repository":%q,"number":%d}`, renamed, intermediatePull))
			apitest.SeedExec(t, child.Database, "the parent's report holds the GitHub ids of its pull", `update workflow_run_reports
				set pull_repository_id = $2, pull_request_id = $3 where id = $1`,
				deliveryReceipt, repositoryID, apitest.TestPullID(repositoryID, intermediatePull))
			input := report.TaskDependencyResult{Issue: child.Issue, TaskKey: "default/work", Attempt: childAttempt, Repository: tc.placement.Repository, Revision: childCommit}
			apitest.SeedExec(t, child.Database, "bind the parent's delivery to the accepted child revision", `update workflow_task_attempts
				set task = jsonb_set(task, '{dependency_inputs}', $3::jsonb) where issue_key = $1 and id = $2`,
				parent.Issue, deliveryAttempt, []report.TaskDependencyResult{input})

			observe := func(issue string, number int, head, merge string) {
				t.Helper()
				at := time.Now().UTC()
				pull := delivery.PullRequestHead{Repo: renamed, Number: number, HeadSHA: head, HeadRef: "legion/" + issue,
					BaseRef: "main", State: "open", IssueKey: &issue, AttributionSource: "title", AttributionComplete: true,
					VerifiedHeadRepository: renamed, EventAt: &at, CheckedAt: &at,
					PullRepositoryID: repositoryID, PullRequestID: apitest.TestPullID(repositoryID, number)}
				if merge != "" {
					pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merge, &at
				}
				if err := delivery.UpsertPullRequestHead(t.Context(), child.Database.Pool, api.ServerDepsForTest(child.Served).Events, pull); err != nil {
					t.Fatalf("record %s#%d for %s: %v", renamed, number, issue, err)
				}
			}
			observe(terminalIssue, terminalPull, apitest.IntegrationCommit, "")
			observe(parent.Issue, intermediatePull, apitest.HeadCommit, apitest.IntegrationCommit)
			observe(terminalIssue, terminalPull, apitest.IntegrationCommit, apitest.MergeCommit)
			apitest.SeedExec(t, child.Database, "the protected merge contains the child's exact accepted commit", `insert into commit_holds
				(repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now())`, renamed, apitest.MergeCommit, childCommit)
			d1 := apitest.ReadAfterMerge(t, child.Handler, child.Issue)["d1"]
			if !tc.credited {
				if len(d1.ComparedWith) != 0 {
					t.Fatalf("the child's check with a placement under the old name without an id compares with %+v, want no base from the parent's merge", d1.ComparedWith)
				}
			} else {
				apitest.WantBases(t, "the child's check uses the parent's protected merge in the renamed repository", d1, apitest.BranchBasis("main", apitest.MergeCommit))
			}
			check := "dispatch://" + child.Issue + "/artifact/verification-md#b-d1"
			testserver.RecordAfterMerge(t, child.Handler, child.Issue, check, "tester", "pass", apitest.MergeCommit)
			request := uuid.NewString()
			response := child.Close(t, child.Daemon, request, child.Revision(t))
			if !tc.credited {
				if response.Code == http.StatusOK {
					t.Fatalf("the child closed on its parent's merge with a placement under the old name without an id: %s", response.Body.String())
				}
				if state := child.CloseState(t, child.Daemon); state.State != "open" || child.Events(t, "issue.closed") != 0 {
					t.Fatalf("the child's close state = %+v, want open", state)
				}
				return
			}
			testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
			if mark := child.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified || mark.RequestID == nil || *mark.RequestID != request {
				t.Fatalf("the child's close mark = %+v, want verified for request %s", mark, request)
			}
		})
	}
}
