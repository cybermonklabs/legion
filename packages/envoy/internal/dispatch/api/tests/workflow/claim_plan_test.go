//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func oneClaimTask(id string, previous int) map[string]any {
	return map[string]any{
		"source": "claim", "generation": 0, "version": previous + 1, "previous_version": previous,
		"tasks": []map[string]any{{"id": id, "steps": []string{"tester"}}},
	}
}

func TestClaimPlanRepeatOfTheCurrentRevisionWritesNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskWorkflowRig(t)
	holder := rig.Worker(t, "claim-plan-retry-holder")
	apitest.WantStatus(t, "take the claim", rig.Call(t, http.MethodPut, "/claim", holder, map[string]any{}), http.StatusOK)
	path, key := "/plans/"+uuid.NewString(), uuid.NewString()
	send := func(body map[string]any) *httptest.ResponseRecorder {
		request := rig.RequestFor(t, http.MethodPut, path, holder, body)
		request.Header.Set("Idempotency-Key", key)
		return rig.Serve(request)
	}
	for index, attempt := range []string{"original version", "identical retry"} {
		response := apitest.WantStatus(t, attempt, send(oneClaimTask("prepare", 0)), http.StatusOK)
		if apitest.Replayed(response) != (index == 1) {
			t.Fatalf("%s replayed = %t", attempt, apitest.Replayed(response))
		}
		reply := apitest.DecodeBody[model.PlanRecord](t, response)
		if reply.Version == nil || *reply.Version != 1 {
			t.Fatalf("%s answered with version %+v, want version 1", attempt, reply)
		}
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from events where type = 'issue.claim_plan_changed' and issue_key = $1`, rig.Issue.Key); got != 1 {
		t.Fatalf("the original and its retry recorded %d changes, want 1", got)
	}
	apitest.RequireRefused(t, send(oneClaimTask("different", 0)), http.StatusUnprocessableEntity, "KEY_REUSED")
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, holder, oneClaimTask("different", 0)),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	apitest.WantStatus(t, "save the next revision",
		rig.Call(t, http.MethodPut, path, holder, oneClaimTask("deliver", 1)), http.StatusOK)
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, path, holder, oneClaimTask("prepare", 0)),
		http.StatusConflict, "RUN_REPORT_CONFLICT")
	apitest.WantStatus(t, "release the claim", rig.Call(t, http.MethodDelete, "/claim", holder, map[string]any{}), http.StatusOK)
	apitest.RequireRefused(t, send(oneClaimTask("prepare", 0)), http.StatusForbidden, "STEP_WRITER")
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
		rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), holder, oneClaimTask("prepare", 0)), http.StatusOK)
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
		rig.Call(t, http.MethodPut, "/plans/"+id, first, oneClaimTask("prepare", 0)), http.StatusOK)
	apitest.WantStatus(t, "release the first claim", rig.Call(t, http.MethodDelete, "/claim", first, map[string]any{}), http.StatusOK)
	apitest.WantStatus(t, "take the new claim", rig.Call(t, http.MethodPut, "/claim", later, map[string]any{}), http.StatusOK)
	apitest.RequireRefused(t, rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), later, oneClaimTask("deliver", 0)),
		http.StatusConflict, "RUN_REPORT_CONFLICT", id, "previous_version 1")
	apitest.WantStatus(t, "revise the saved plan under the same id",
		rig.Call(t, http.MethodPut, "/plans/"+id, later, oneClaimTask("deliver", 1)), http.StatusOK)
}
