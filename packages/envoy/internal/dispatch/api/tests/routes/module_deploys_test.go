//go:build testhooks

package routes_test

import "net/url"

var _ = routeProbeQueriesByModule.Add("routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"deploys": func(owned crossProject) map[string]string {
		return map[string]string{
			"GET /api/v2/deploys": url.Values{"repo": {owned.deployRepo}}.Encode(),
		}
	},
})
