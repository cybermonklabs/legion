//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const claimPlanPath = "/claim-plan"

func oneClaimTask(planID, taskID string, previous int) map[string]any {
	return map[string]any{
		"id": planID, "version": previous + 1, "previous_version": previous,
		"tasks": []map[string]any{{"id": taskID, "steps": []string{"tester"}}},
	}
}

func TestClaimPlanRepeatOfTheCurrentRevisionWritesNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	holder := rig.Worker(t, "claim-plan-retry-holder")
	apitest.WantStatus(t, "take the claim", rig.Call(t, http.MethodPut, "/claim", holder, map[string]any{}), http.StatusOK)
	id, key := uuid.NewString(), uuid.NewString()
	send := func(body map[string]any) *httptest.ResponseRecorder {
		request := rig.RequestFor(t, http.MethodPut, claimPlanPath, holder, body)
		request.Header.Set("Idempotency-Key", key)
		return rig.Serve(request)
	}
	for index, attempt := range []string{"original version", "identical retry"} {
		response := apitest.WantStatus(t, attempt, send(oneClaimTask(id, "prepare", 0)), http.StatusOK)
		if apitest.Replayed(response) != (index == 1) {
			t.Fatalf("%s replayed = %t", attempt, apitest.Replayed(response))
		}
		reply := apitest.DecodeBody[model.StepClaimPlan](t, response)
		if reply.ID != id || reply.Version != 1 {
			t.Fatalf("%s answered with version %+v, want version 1", attempt, reply)
		}
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from events where type = 'issue.claim_plan_changed' and issue_key = $1`, rig.Issue.Key); got != 1 {
		t.Fatalf("the original and its retry recorded %d changes, want 1", got)
	}
	apitest.RequireRefused(t, send(oneClaimTask(id, "different", 0)), http.StatusUnprocessableEntity, "KEY_REUSED")
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, claimPlanPath, holder, oneClaimTask(id, "different", 0)),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	apitest.WantStatus(t, "save the next revision",
		rig.Call(t, http.MethodPut, claimPlanPath, holder, oneClaimTask(id, "deliver", 1)), http.StatusOK)
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, claimPlanPath, holder, oneClaimTask(id, "prepare", 0)),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	apitest.WantStatus(t, "release the claim", rig.Call(t, http.MethodDelete, "/claim", holder, map[string]any{}), http.StatusOK)
	apitest.RequireRefused(t, send(oneClaimTask(id, "prepare", 0)), http.StatusForbidden, "STEP_WRITER")
}

func TestClaimPlanKeepsWorkflowTasksInTheirOriginalMember(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	rig.WriteStep(t, rig.Issue, uuid.NewString(), apitest.TourTaskStart("alpha", 1))
	type stepsRead struct {
		Tasks      json.RawMessage  `json:"tasks"`
		ClaimTasks []model.StepTask `json:"claim_tasks"`
	}
	read := func() stepsRead {
		path := "/api/v1/issues/" + rig.Issue.Key + "/steps"
		return apitest.DecodeBody[stepsRead](t, apitest.WantStatus(t, "read the original steps endpoint",
			apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice"), http.StatusOK))
	}
	before := read()
	holder := rig.Worker(t, "claim-plan-read-holder")
	apitest.WantStatus(t, "take the claim", rig.Call(t, http.MethodPut, "/claim", holder, map[string]any{}), http.StatusOK)
	apitest.WantStatus(t, "write a claim plan",
		rig.Call(t, http.MethodPut, claimPlanPath, holder, oneClaimTask(uuid.NewString(), "prepare", 0)), http.StatusOK)
	after := read()
	if string(after.Tasks) != string(before.Tasks) {
		t.Fatalf("the claim plan changed the workflow task list from %s to %s", before.Tasks, after.Tasks)
	}
	if len(after.ClaimTasks) != 1 || after.ClaimTasks[0].Task != "prepare" {
		t.Fatalf("steps read did not report the outline in claim_tasks: %+v", after.ClaimTasks)
	}
}

func TestClaimPlanLaterHolderUsesTheSavedIDAndVersion(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	first := rig.Worker(t, "claim-plan-first-holder")
	later := rig.Worker(t, "claim-plan-later-holder")
	id := uuid.NewString()
	apitest.WantStatus(t, "take the first claim", rig.Call(t, http.MethodPut, "/claim", first, map[string]any{}), http.StatusOK)
	apitest.WantStatus(t, "write the first plan",
		rig.Call(t, http.MethodPut, claimPlanPath, first, oneClaimTask(id, "prepare", 0)), http.StatusOK)
	apitest.WantStatus(t, "release the first claim", rig.Call(t, http.MethodDelete, "/claim", first, map[string]any{}), http.StatusOK)
	apitest.WantStatus(t, "take the new claim", rig.Call(t, http.MethodPut, "/claim", later, map[string]any{}), http.StatusOK)
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, claimPlanPath, later, oneClaimTask(uuid.NewString(), "deliver", 0)),
		http.StatusConflict, "RUN_REPORT_CONFLICT", id, "previous_version 1")
	apitest.WantStatus(t, "revise the saved plan under the same id",
		rig.Call(t, http.MethodPut, claimPlanPath, later, oneClaimTask(id, "deliver", 1)), http.StatusOK)
}

func TestClaimPlanConcurrentRevisionsHaveOneWinner(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	holder := rig.Worker(t, "claim-plan-race-holder")
	id := uuid.NewString()
	apitest.WantStatus(t, "take the claim", rig.Call(t, http.MethodPut, "/claim", holder, map[string]any{}), http.StatusOK)
	apitest.WantStatus(t, "write the first plan",
		rig.Call(t, http.MethodPut, claimPlanPath, holder, oneClaimTask(id, "prepare", 0)), http.StatusOK)
	tasks := []string{"build", "review", "test", "deliver"}
	responses := make([]*httptest.ResponseRecorder, len(tasks))
	var writers sync.WaitGroup
	for index, task := range tasks {
		request := rig.RequestFor(t, http.MethodPut, claimPlanPath, holder, oneClaimTask(id, task, 1))
		writers.Go(func() { responses[index] = rig.Serve(request) })
	}
	writers.Wait()
	var won int
	for _, response := range responses {
		if response.Code == http.StatusOK {
			won++
		} else {
			apitest.RequireRefused(t, response, http.StatusConflict, "RUN_REPORT_CONFLICT")
		}
	}
	if won != 1 {
		t.Fatalf("%d concurrent writes saved version 2, want 1", won)
	}
}

func TestClaimPlanCannotBeRevisedWhenLegionTakesTheIssue(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	holder := rig.Worker(t, "claim-plan-takeover-holder")
	id := uuid.NewString()
	apitest.WantStatus(t, "take the claim", rig.Call(t, http.MethodPut, "/claim", holder, map[string]any{}), http.StatusOK)
	apitest.WantStatus(t, "write the first plan",
		rig.Call(t, http.MethodPut, claimPlanPath, holder, oneClaimTask(id, "prepare", 0)), http.StatusOK)
	apitest.WantStatus(t, "assign the issue to Legion while the claim is held",
		rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{"labels_add": []string{"legion"}}), http.StatusOK)
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, claimPlanPath, holder, oneClaimTask(id, "deliver", 1)),
		http.StatusForbidden, "STEP_WRITER", "managed by Legion")
}

func TestClaimPlanPreservesHistoricalLegionRunsHeader(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	rig := testserver.NewDependencyPlanIssue(t, tour, "prepare")
	path := testserver.WithAsOf(t, "/api/v2/issues/"+rig.Issue.Key+"/runs", apitest.DatabaseCut(t, tour.Database))
	response := apitest.WantStatus(t, "read Legion runs at a cut",
		apitest.DispatchRequest(t, tour.Handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
	if got := response.Header().Get(contracts.DispatchAsOfAbsentHeader); got != "/holders,/holders_revision" {
		t.Fatalf("historical Legion runs name %q absent, want /holders,/holders_revision", got)
	}
}

func TestClaimPlanCannotBeSavedAfterTheIssueCloses(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	holder := rig.Worker(t, "claim-plan-closed-holder")
	apitest.WantStatus(t, "take the claim", rig.Call(t, http.MethodPut, "/claim", holder, map[string]any{}), http.StatusOK)
	apitest.WantStatus(t, "close the issue",
		rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]any{"status": "done"}), http.StatusOK)
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, claimPlanPath, holder, oneClaimTask(uuid.NewString(), "prepare", 0)),
		http.StatusForbidden, "STEP_WRITER")
}
