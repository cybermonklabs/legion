//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestUnassignedReviewUsesAttestedPullInsteadOfMergedOpeningPull(t *testing.T) {
	t.Parallel()
	const repo, openingPull, producerPull = apitest.SettlementRepo, 73, apitest.SettlementPull
	const openingHead, producerHead = apitest.TaskWorkflowHead, apitest.LifecycleNextHead

	rig := testserver.NewTaskWorkflowRig(t)
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, project, repo)
	testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
	created := apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": project, "title": "Review a producer's pull after the opening pull merges",
		"external": fmt.Sprintf("https://github.com/%s/pull/%d", repo, openingPull), "force": true,
	}, "alice", "open-issue-for-producer-review")
	rig.Issue = apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "open the issue for its pull", created, http.StatusCreated))

	observe := signedPullConsumer(t, rig, false, signedPullBase)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	body := "Dispatch: " + rig.Issue.Key
	repositoryID, openingPullID := apitest.TestPullIDs(repo, openingPull)
	_, producerPullID := apitest.TestPullIDs(repo, producerPull)
	observe(repo, openingPull, repositoryID, openingPullID, at, "opened", body)
	observe(repo, openingPull, repositoryID, openingPullID, at.Add(time.Second), "closed", body)
	checkSignedPullHead(t, rig, repo, openingPull, repositoryID, openingPullID, "merged", rig.Issue.Key, true, false)
	if ref := testserver.ReadOriginalPullWorkflow(t, rig).OpeningGitHubReference; ref == nil ||
		ref.Kind != "pull_request" || ref.Repository != repo || ref.Number != openingPull {
		t.Fatalf("issue opening reference = %+v, want %s#%d", ref, repo, openingPull)
	}
	observe(repo, producerPull, repositoryID, producerPullID, at.Add(2*time.Second), "opened", body, func(head map[string]any) {
		head["sha"], head["ref"] = producerHead, "legion/producer"
	})
	rig.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, producerPull), func(w http.ResponseWriter, _ *http.Request) {
		githubRepo := map[string]any{"id": repositoryID, "full_name": repo}
		core.WriteJSON(w, http.StatusOK, map[string]any{
			"id": producerPullID, "number": producerPull, "state": "open",
			"base": map[string]any{"repo": githubRepo, "sha": signedPullBase, "ref": "main"},
			"head": map[string]any{"repo": githubRepo, "sha": producerHead, "ref": "legion/producer"},
		})
	})

	rig.SetPlan(t,
		map[string]any{"id": "work", "role": "implementer", "merges": true},
		map[string]any{"id": "review", "role": "reviewer", "attests": []string{"work"}},
	)
	team := uuid.NewString()
	producer := rig.Worker(t, "session-attested-producer")
	work := rig.Take(t, "work", team)
	producerBinding := report.Binding{
		TeamRun: team, Session: producer.Token, BindingID: uuid.NewString(), ReadinessRevision: rig.LaunchRevision(t, work),
		Repository: repo, Revision: producerHead, PullRequest: producerPull,
	}
	apitest.WantStatus(t, "confirm the producer's exact pull and head",
		rig.Call(t, http.MethodPut, "/runs/"+work+"/launches/1"+apitest.DurableReportBind, rig.Daemon, producerBinding), http.StatusOK)
	produced := report.ResultPullRequest{Repository: repo, Number: producerPull, RepositoryID: repositoryID, PullID: producerPullID}
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the producer's launch-bound report",
		rig.Submit(t, work, producerBinding.BindingID, producer, report.Facts{
			Summary: "Finished the work under review", Body: "{}", Commit: producerHead, PullRequest: &produced,
		}), http.StatusOK))
	if receipt.Status != report.Accepted || !receipt.ForLaunch(rig.Issue.Key, work, 1, producer.Token) ||
		receipt.Commit != producerHead || receipt.PullRequest == nil || *receipt.PullRequest != produced {
		t.Fatalf("producer receipt = %+v, want an accepted report on launch 1 of %s for %+v at %s", receipt, work, produced, producerHead)
	}

	review := rig.Take(t, "review", team)
	binding := report.Binding{
		TeamRun: team, Session: rig.Worker(t, "session-unassigned-reviewer").Token, BindingID: uuid.NewString(),
		ReadinessRevision: rig.LaunchRevision(t, review), Repository: repo, Revision: producerHead,
	}
	path := "/runs/" + review + "/launches/1" + apitest.DurableReportBind
	countLaunches := func() int64 {
		t.Helper()
		return apitest.CountRows(t, rig.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`,
			rig.Issue.Key, review)
	}
	wrongPull := binding
	wrongPull.PullRequest, wrongPull.Revision = openingPull, openingHead
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, rig.Daemon, wrongPull), http.StatusConflict, "RUN_REPORT_CONFLICT")
	if count := countLaunches(); count != 0 {
		t.Fatalf("refusing the opening pull saved %d reviewer launches, want none", count)
	}

	want := report.Placement{Workspace: "issue", PlaceKey: rig.Issue.Key, Repository: repo, PullRequest: producerPull,
		Revision: producerHead, RepositoryID: repositoryID, PullID: producerPullID}
	for _, operation := range []string{"confirm the reviewer without a pull number", "repeat the same confirmation"} {
		result := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, operation,
			rig.Call(t, http.MethodPut, path, rig.Daemon, binding), http.StatusOK))
		if result.Placement == nil || *result.Placement != want || result.ReviewBase != signedPullBase {
			t.Fatalf("%s returned placement %+v at base %q, want %+v at base %q", operation, result.Placement, result.ReviewBase, want, signedPullBase)
		}
	}
	var saved report.Placement
	err := rig.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = 1 and binding_id = $3::uuid`,
		rig.Issue.Key, review, binding.BindingID).Scan(&saved)
	if err != nil || saved != want {
		t.Fatalf("stored reviewer placement = %+v, want %+v: %v", saved, want, err)
	}
	if count := countLaunches(); count != 1 {
		t.Fatalf("confirming the same reviewer launch twice saved %d launches, want one", count)
	}
}
