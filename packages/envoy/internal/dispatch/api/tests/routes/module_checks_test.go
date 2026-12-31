//go:build testhooks

package routes_test

import (
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/issues/{key}/result-carries":         {postCall: noObject},
	"POST /api/v2/issues/{key}/result-carries/dry-run": {postCall: noObject},
	"POST /api/v2/issues/{key}/results":                {postCall: noObject},
	"POST /api/v2/issues/{key}/results/dry-run":        {postCall: noObject},
})

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/issues/{key}/result-carries":         noObject,
	"POST /api/v1/issues/{key}/result-carries/dry-run": noObject,
})

var _ = routeProbeQueriesByModule.Add("routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"checks": func(owned crossProject) map[string]string {
		stampQuery := url.Values{
			"issue": {owned.issue}, "owner": {"acme"}, "repo": {"widgets"},
			"number": {"17"}, "sha": {strings.Repeat("a", 40)},
		}.Encode()
		return map[string]string{
			"GET /api/v1/ci-verification": stampQuery,
			"GET /api/v2/ci-verification": stampQuery,
		}
	},
})
