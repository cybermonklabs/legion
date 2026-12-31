//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// fromAgentSetting changes the request of the tour's step "a person's change of the model", not the
// route's first step, which is the session's own report of its held messages.
func fromAgentSetting(change func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest) func(*testing.T, *testserver.RouteTour, testserver.TourRequest) testserver.TourRequest {
	return func(t *testing.T, tour *testserver.RouteTour, _ testserver.TourRequest) testserver.TourRequest {
		t.Helper()
		for _, step := range testserver.TourSteps() {
			if step.Name == testserver.AgentSettingStep {
				return change(t, tour, step.Setup(t, tour))
			}
		}
		t.Fatalf("the tour has no step %q", testserver.AgentSettingStep)
		return testserver.TourRequest{}
	}
}
