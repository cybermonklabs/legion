package api

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func init() { addTourSteps("ci-reports", ciReportTourSteps) }

func ciReportTourSteps() []tourStep {
	missing := []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}}
	return []tourStep{
		{Method: http.MethodGet, Pattern: "/projects/{key}/ci-targets", Status: http.StatusOK, Missing: missing,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"key": tour.project(t)}, As: tourPerson("alice"),
					Query: url.Values{"commit": {actionsScheduleCommit}, "target": {reportedTarget}}}
			}},
		{Method: http.MethodPost, Pattern: "/projects/{key}/ci-targets", Status: http.StatusCreated,
			Missing: missing, UndeclaredBody: apicode.ResultInput,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tour.ciReportRequest(t, "go-checks", targetReportBody(actionsScheduleCommit))
			}},
		{Method: http.MethodPost, Pattern: "/projects/{key}/ci-selections", Status: http.StatusCreated,
			Missing: missing, UndeclaredBody: apicode.ResultInput,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tour.ciReportRequest(t, "selection-report", selectionReportBody(actionsScheduleCommit, actionsScheduleCommit, ""))
			}},
	}
}

func (tour *routeTour) ciReportRequest(t *testing.T, job string, body any) tourRequest {
	t.Helper()
	project := tour.project(t)
	seedExec(t, tour.database, "the CI report project's repository", `update projects set default_repo=$2 where key=$1`, project, actionsRepository)
	seedExec(t, tour.database, "the CI report project's repository IDs",
		`insert into project_default_repo_ids(project,repo,repo_id,owner_id) values($1,$2,$3,$4)`,
		project, actionsRepository, specGitHubRepositoryID, specGitHubOwnerID)
	const installation = 177
	repo := "/repos/" + actionsRepository
	answer := func(method, path string, status int, body any) {
		tour.github.answer(method, path, func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, status, body) })
	}
	answer(http.MethodGet, repo+"/installation", http.StatusOK, map[string]any{
		"id": installation, "app_slug": "dispatch-tour", "permissions": map[string]string{"contents": "read", "checks": "read", "actions": "read"},
	})
	answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", installation), http.StatusCreated,
		map[string]any{"token": "ghs_tour_ci", "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
	checkRun := reportRelayCheckRun
	if job != "selection-report" {
		checkRun = actionsScheduleCheckRun
	}
	id := strconv.FormatInt(checkRun, 10)
	producer := strconv.FormatInt(reportTargetsCheckRun, 10)
	answer(http.MethodGet, repo+"/check-runs/"+id, http.StatusOK, map[string]any{
		"id": checkRun, "name": job, "head_sha": actionsScheduleCommit,
	})
	answer(http.MethodGet, repo+"/actions/jobs/"+producer, http.StatusOK, map[string]any{
		"id": reportTargetsCheckRun, "name": "targets", "run_id": reportProbeRunID, "run_attempt": 1,
		"head_sha": actionsScheduleCommit, "check_run_url": "https://api.github.com" + repo + "/check-runs/" + producer,
	})
	workflow := actionsCIWorkflow + reportRelayJobs
	answer(http.MethodGet, repo+"/contents/"+actionsCIWorkflowPath, http.StatusOK, map[string]any{
		"type": "file", "path": actionsCIWorkflowPath, "size": len(workflow), "encoding": "base64",
		"content": base64.StdEncoding.EncodeToString([]byte(workflow)),
	})
	return tourRequest{Path: map[string]string{"key": project}, Body: body,
		As: tourBearer(tour.actionsTokens.actionsToken(t, actionsProbeOwnClaims,
			eventRun("schedule", "refs/heads/main", actionsScheduleCommit, checkRun))),
	}
}
