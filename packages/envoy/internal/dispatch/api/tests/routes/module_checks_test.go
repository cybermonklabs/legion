//go:build testhooks

package routes_test

import (
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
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
			"GET /api/v2/ci-verification": stampQuery,
		}
	},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/issues/{key}/checks": {
		{Name: "an at that is no commit", Change: refusalQuery("at", "not-a-commit"), Code: apicode.InvalidQuery},
		{Name: "an empty check", Change: refusalQuery("check", ""), Code: apicode.InvalidQuery},
	},
})
