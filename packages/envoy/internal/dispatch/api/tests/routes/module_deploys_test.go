//go:build testhooks

package routes_test

import (
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/deploys": {postCall: noObject},
})

var _ = routeProbeQueriesByModule.Add("routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"deploys": func(owned crossProject) map[string]string {
		return map[string]string{
			"GET /api/v2/deploys": url.Values{"repo": {owned.deployRepo}}.Encode(),
		}
	},
})
