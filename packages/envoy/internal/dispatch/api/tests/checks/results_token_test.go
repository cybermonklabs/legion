//go:build testhooks

package checks_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apptest"
)

// (withinProjectScope) finds the project the token names. The results write answers the mounted
func resultsLimitedToken() testserver.LimitedToken {
	return testserver.LimitedToken{
		Kind: "a results token",
		Answer: func(jkt string) ciphertoken.Introspection {
			return apitest.ResultsOnlyToken(jkt, apitest.ResultsTokenProject)
		},
		Listed:  func(route core.ApiRouteForTest) bool { return route.ResultsScope || route.CallerIntrospection },
		Refusal: apicode.ResultsOnlyToken.Name(),
		ListAnswers: map[string]apitest.LimitedAnswer{
			"POST /api/v1/projects/{key}/results":            {Status: http.StatusBadRequest, Code: "RESULT_INPUT"},
			"POST /api/v2/projects/{key}/spec-check-results": {Status: http.StatusBadRequest, Code: "RESULT_INPUT"},
			"GET /api/v2/openapi":                            {Status: http.StatusOK, Code: ""},
			"POST /api/v2/me/capability-checks":              {Status: http.StatusOK, Code: ""},
			"GET /api/v2/me/invocations/{id}":                {Status: http.StatusOK, Code: ""},
		},
		Seed: func(t *testing.T, rig *testserver.BrokerTokenRig) {
			t.Helper()
			if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": apitest.ResultsTokenProject, "name": "Test"}); created.Code != http.StatusCreated {
				t.Fatalf("create project %s: status=%d body=%s", apitest.ResultsTokenProject, created.Code, created.Body.String())
			}
		},
	}
}

// If this test fails because it is brittle, delete it.
func TestEveryRowTheResultsListDoesNotNameRefusesAResultsTokenBeforeItsHandler(t *testing.T) {
	t.Parallel()
	testserver.WalkEveryChainWith(t, resultsLimitedToken(), apptest.RegisterModules, apptest.ReadOnlyTable())
}

func TestTheMountedServerServesAResultsTokenOnTheResultsListAlone(t *testing.T) {
	t.Parallel()
	testserver.WalkTheMountedServerWith(t, resultsLimitedToken(), apptest.RegisterModules, apptest.ReadOnlyTable())
}
