//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apidocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func workflowCreateProofFixtures() []createProofFixture {
	fixtures := []createProofFixture{
		{
			Route:   "PUT /api/v2/issues/{key}/steps/{id}",
			Variant: "full-identity-step-create",
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				return tour, testserver.StepWriteOf(tour.Issue(t), uuid.NewString(), apitest.TourStepStart())
			},
			Status: http.StatusOK,
			Stores: map[string]int{"workflow_nodes": 1},
		},
		{
			Route:   "PUT /api/v2/issues/{key}/steps/{id}/experiment",
			Variant: "full-identity-experiment-step-create",
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				body := apitest.TourStepStart()
				maps.Copy(body, apitest.TourExperiment())
				return tour, testserver.StepWriteOf(tour.Issue(t), uuid.NewString(), body)
			},
			Change: func(t *testing.T, request testserver.TourRequest) testserver.TourRequest {
				t.Helper()
				body := maps.Clone(request.Body.(map[string]any))
				body["variant"] = "a"
				request.Body = body
				return request
			},
			Status: http.StatusOK,
			Stores: map[string]int{"workflow_nodes": 1},
		},
		{
			Route:   "PUT /api/v2/issues/{key}/steps/{id}/rating",
			Variant: "full-identity-rated-retro-create",
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				body := apitest.TourRetroStart()
				maps.Copy(body, apitest.TourRating())
				return tour, testserver.StepWriteOf(tour.Issue(t), uuid.NewString(), body)
			},
			Status: http.StatusOK,
			Stores: map[string]int{"workflow_nodes": 1},
		},
		{
			Route:   "PUT /api/v2/issues/{key}/steps/{id}/commit-set",
			Variant: "full-identity-commit-step-create",
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				body := apitest.TourStepStart()
				delete(body, "started_at")
				maps.Copy(body, apitest.TourCommits())
				return tour, testserver.StepWriteOf(tour.Issue(t), uuid.NewString(), body)
			},
			Status: http.StatusOK,
			Stores: map[string]int{"workflow_nodes": 1},
		},
	}
	for _, endpoint := range []struct {
		route string
		state bool
	}{
		{route: "POST /api/v1/asks/{id}/answer"},
		{route: "PUT /api/v2/asks/{id}/state", state: true},
	} {
		for _, answer := range []struct {
			variant  string
			selected string
			text     string
		}{
			{variant: "approval-approved", selected: "Approve"},
			{variant: "approval-changes-requested", selected: "Request changes", text: "Name the rollback path."},
		} {
			for _, verification := range []bool{false, true} {
				variant, reviews := answer.variant+"-spec", 1
				if verification {
					variant, reviews = variant+"-and-verification", 2
				}
				var covered []model.AskApprovalDocument
				var issueKey string
				fixtures = append(fixtures, createProofFixture{
					Route:   endpoint.route,
					Variant: variant,
					Arm:     "answered",
					Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
						issue := tour.Issue(t)
						issueKey = issue.Key
						covered = []model.AskApprovalDocument{{ArtifactID: issue.Document, Version: apitest.LatestVersion(t, tour.Database, issue.Document).Number}}
						if verification {
							document := tour.IssueDocument(t, issue.Key, "verification.md", "# Verification\n\nOne.\n")
							covered = append(covered, model.AskApprovalDocument{ArtifactID: document.ID, Version: apitest.LatestVersion(t, tour.Database, document.ID).Number})
						}
						opened := apitest.DispatchRequest(t, tour.Handler, http.MethodPost,
							"/api/v1/artifacts/"+issue.Document+"/approval-requests", map[string]any{
								"summary": "The tour asks for the spec's approval.", "include_verification": verification,
							}, "alice")
						if opened.Code != http.StatusCreated {
							t.Fatalf("open approval request: %d %s", opened.Code, opened.Body.String())
						}
						approval := apitest.DecodeBody[apidocuments.ApprovalRequestResponseForTest](t, opened)
						if approval.Ask == nil || approval.Ask.ID == "" {
							t.Fatalf("approval request names no ask: %s", opened.Body.String())
						}
						body := map[string]any{
							"selected": []string{answer.selected}, "expected_edited_at": approval.Ask.EditedAt,
						}
						if answer.text != "" {
							body["text"] = answer.text
						}
						if endpoint.state {
							body["state"] = "answered"
						}
						return tour, testserver.TourRequest{
							Path: map[string]string{"id": approval.Ask.ID}, Body: body, As: testserver.TourPerson("alice"),
						}
					},
					Before: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent) {
						ask, _, _ := createProofAskState(t, tour, request.Path["id"])
						if ask.IssueKey == nil || *ask.IssueKey != issueKey || ask.Approval == nil || len(ask.Approval.Documents) != len(covered) {
							t.Fatalf("approval fixture lost its setup owner or covered documents: %+v", ask)
						}
						for index, document := range covered {
							stored := ask.Approval.Documents[index]
							if stored.ArtifactID != document.ArtifactID || stored.Version != document.Version {
								t.Fatalf("approval document %d differs from setup: %+v want %+v", index, stored, document)
							}
						}
						return createProofApprovalEffects(t, request, issueKey, slices.Clone(covered), answer.selected)
					},
					Status: http.StatusOK,
					Stores: map[string]int{"artifact_reviews": reviews},
				})
			}
		}
	}
	for _, endpoint := range []struct {
		route string
		state bool
	}{
		{route: "POST /api/v1/comments/{id}/accept"},
		{route: "PUT /api/v2/comments/{id}/state", state: true},
	} {
		for _, kind := range []string{"replace", "insert", "delete"} {
			fixtures = append(fixtures, createProofFixture{
				Route:   endpoint.route,
				Variant: "anchored-" + kind + "-suggestion-accepted",
				Arm:     "accepted",
				Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					_, id := createProofAnchoredComment(t, tour, kind)
					body := map[string]any{}
					if endpoint.state {
						body["state"] = "accepted"
					}
					return tour, testserver.TourRequest{Path: map[string]string{"id": id}, Body: body, As: testserver.TourPerson("alice")}
				},
				Status: http.StatusOK,
				Stores: map[string]int{"doc_updates": 2, "artifact_versions": 1},
			})
		}
	}
	fixtures = append(fixtures,
		createProofFixture{
			Route:   "PUT /api/v2/going-runs/{id}/plan-review",
			Variant: "approve-decision-step",
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				return testserver.CommandTourRun(false)(t)
			},
			Before: createProofBeforePlanReview,
			Status: http.StatusOK,
			Stores: map[string]int{"going_run_steps": 1},
		},
		createProofFixture{
			Route:   "PUT /api/v2/going-runs/{id}/plan-review",
			Variant: "reject-decision-step",
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				tour, request := testserver.CommandTourRun(false)(t)
				review := request.Body.(apigoing.GoingReviewInputForTest)
				review.Decision = "reject"
				review.Rows = nil
				request.Body = review
				return tour, request
			},
			Before: createProofBeforePlanReview,
			Status: http.StatusOK,
			Stores: map[string]int{"going_run_steps": 1},
		},
		createProofFixture{
			Route:   "PUT /api/v2/going-runs/{id}/reversal",
			Variant: "reject-landed-suggestion-document-update",
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				fixture := testserver.SeedCommandDocument(t, testserver.NewCommandWitness(t))
				plan := fixture.ApproveDocument(t, "Put the current ferry map before the new opening time.", fixture.SuggestChange(t), 0)
				return &testserver.RouteTour{Handler: fixture.Alice, Database: fixture.Db, Served: fixture.Server}, testserver.TourRequest{
					Path: map[string]string{"id": plan.Run},
				}
			},
			Before: createProofBeforeReversal,
			Status: http.StatusOK,
			Stores: map[string]int{"doc_updates": 2},
		},
	)
	return fixtures
}
