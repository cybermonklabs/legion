//go:build testhooks

package issuestate_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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
				`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				 values ($1, 'main', 'base', '{}', now()), ($2, 'main', 'base', '{}', now())`, apitest.CloseRepo, apitest.InclusionRepo)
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
