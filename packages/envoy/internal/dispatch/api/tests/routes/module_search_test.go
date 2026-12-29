//go:build testhooks

package routes_test

import (
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]v2CreateCall{
	"POST /api/v2/search-records/{id}/opened-hits": {postCall: noObject},
})

var _ = apitest.AddRows(routeProbeQueriesByModule, "routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"search": func(owned crossProject) map[string]string {
		return map[string]string{
			"GET /api/v1/search-records": routeProbeSearchedWindow(),
			"GET /api/v2/search-results": url.Values{"q": {"project"}}.Encode(),
			"GET /api/v2/search-records": routeProbeSearchedWindow(),
		}
	},
})
