//go:build testhooks

package app_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/approvals"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheApprovalWritesOfADocumentAreCalledWithTheirOwnTypes calls the approval request, which needs no
// body, and the plan review on a composed server, each with the input and the output that its operation
// declares.
func TestTheApprovalWritesOfADocumentAreCalledWithTheirOwnTypes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "bob")
	served := apptest.New(t, apptest.WithDatabase(database)).Mux
	client, address := calledAs(t, "alice", served)
	apitest.CreateTestProject(t, served, "ACME")
	issue := apitest.AsOfIssue(t, served, map[string]any{"project": "ACME", "title": "Ship it", "spec": "# Ship it\n\nOne page.\n", "assignee": "bob"})
	plan := apitest.AsOfUpload(t, served, "/api/v1/issues/"+issue.Key, "plan.md", "# Plan\n\nOne step.\n")
	for _, document := range []string{issue.PrimaryArtifactID, plan.ID} {
		testwait.Until(t, "document "+document+" to owe no settlement", func() (bool, bool) {
			owes := apitest.DocumentOwesSettlement(t, database, document)
			return owes, !owes
		})
	}

	for _, want := range []int{http.StatusCreated, http.StatusOK} {
		asked, err := apptest.Call(t.Context(), approvals.Request, client, address, approvals.RequestInput{ID: issue.PrimaryArtifactID})
		if err != nil || asked.Status != want || asked.Output.Body.Ask == nil || asked.Output.Body.ArtifactID != issue.PrimaryArtifactID || asked.Output.Body.Version != 1 {
			t.Fatalf("the approval request answered %d %+v, %v, want %d and the ask for version 1 of the spec", asked.Status, asked.Output, err, want)
		}
	}

	reviewed, err := apptest.Call(t.Context(), approvals.ReviewPlan, client, address, approvals.ReviewPlanInput{
		ID: plan.ID, Body: approvals.CreatePlanReviewInput{Version: 1},
	})
	if err != nil || reviewed.Status != http.StatusCreated || reviewed.Output.Body.ArtifactID != plan.ID || reviewed.Output.Body.Version != 1 || reviewed.Output.Body.State != "approved" {
		t.Fatalf("the plan review answered %d %+v, %v, want 201 and the approval of version 1 of the plan", reviewed.Status, reviewed.Output, err)
	}
	_, err = apptest.Call(t.Context(), approvals.Request, client, address, approvals.RequestInput{ID: plan.ID})
	if problem := (*routing.Problem)(nil); !errors.As(err, &problem) || problem.Code() != "PLAN_APPROVED_BY_REVIEW" {
		t.Errorf("the approval request of the plan gave %v, want PLAN_APPROVED_BY_REVIEW", err)
	}
}
