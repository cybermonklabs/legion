//go:build testhooks

package routes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// everyRouteHooks is the API's test hooks switched on (api.TestHooks), for a router whose table is
// every route this build mounts, the hooks included. The production build's twin answers the
// empty switch: that build mounts no hook.
func everyRouteHooks() api.TestHooks { return api.TestHooks{Enabled: true} }

// The test hook's rows of the /api/v1 end's tables, which only this build mounts: the hook asked
// with no credential, so it answers without reaching a store, and the access-log line its 410
// writes after the end, under its route, and under none for a method its route does not serve.
func init() {
	apiV1Requests = append(apiV1Requests, apiV1Request{
		"a test hook", http.MethodPost, "/api/v1/live/_test/disconnect", http.StatusUnauthorized, `</api/v2/_test/live/disconnect>; rel="successor-version"`,
	})
	apiV1EndLoggedRequests = append(apiV1EndLoggedRequests,
		apiV1EndLoggedRequest{http.MethodPost, "/api/v1/live/_test/disconnect", "/api/v1/live/_test/disconnect"},
		apiV1EndLoggedRequest{http.MethodGet, "/api/v1/live/_test/disconnect", unmatchedRoute},
	)
}
