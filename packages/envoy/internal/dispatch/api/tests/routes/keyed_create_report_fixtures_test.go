//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func runReportCreateProofFixtures() []createProofFixture {
	const submission = apitest.RunReportSubmissionPattern
	return []createProofFixture{
		{
			Route: "PUT /api/v2" + submission, Variant: "first-implementer-report", Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				for _, step := range testserver.RunReportTourSteps() {
					if step.Method == http.MethodPut && step.Pattern == submission {
						return tour, step.Setup(t, tour)
					}
				}
				t.Fatalf("the route tour has no PUT %s", submission)
				return tour, testserver.TourRequest{}
			},
			Status: http.StatusOK, Stores: map[string]int{"workflow_run_reports": 1, "workflow_run_report_acceptances": 1, "handoffs": 1},
			ExpectEvents: func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
				return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
					var receipt report.Receipt
					if err := json.Unmarshal(first.Body.Bytes(), &receipt); err != nil {
						t.Fatal(err)
					}
					owner := "issue:" + request.Path["key"]
					return []createProofExpectedEvent{
						createProofEventFields("handoff.recorded", owner, map[string]any{"handoff_id": receipt.HandoffID, "phase": "implement", "version": 1}),
						createProofEventFields(report.Event, owner, map[string]any{"run": request.Path["run"], "receipt": receipt.ID}),
					}
				}
			},
		},
	}
}
