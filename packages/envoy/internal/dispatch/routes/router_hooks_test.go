//go:build testhooks

package routes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const hookRoutesBuilt = true

func everyRouteHooks() core.TestHooks { return core.TestHooks{Enabled: true} }

func init() {
	apiV1Requests = append(apiV1Requests, apiV1Request{
		"a test hook", http.MethodPost, "/api/v1/live/_test/disconnect", http.StatusUnauthorized, `</api/v2/_test/live/disconnect>; rel="successor-version"`,
	})
	apiV1EndLoggedRequests = append(apiV1EndLoggedRequests,
		apiV1EndLoggedRequest{http.MethodPost, "/api/v1/live/_test/disconnect", "/api/v1/live/_test/disconnect", "/api/v1/live/_test/disconnect"},
		apiV1EndLoggedRequest{http.MethodGet, "/api/v1/live/_test/disconnect", unmatchedRoute, "/api/v1/live/_test/disconnect"},
	)
}
