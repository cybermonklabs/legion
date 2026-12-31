//go:build testhooks

package routes_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"net/url"
)

var _ = routeProbeQueriesByModule.Add("routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"deploys": func(owned crossProject) map[string]string {
		return map[string]string{
			"GET /api/v2/deploys": url.Values{"repo": {owned.deployRepo}}.Encode(),
		}
	},
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/deploys": {postCall: noObject},
})
