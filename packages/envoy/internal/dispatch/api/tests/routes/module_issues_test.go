//go:build testhooks

package routes_test

import (
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

var _ = apitest.AddRows(routesNoSeedAnswers, "routesNoSeedAnswers", map[string]string{
	"GET /api/v2/issues/{key}/subscribers": "an Envoy listener (ENVOY_URL)",
})

var _ = apitest.AddRows(routesWithTheirOwnValidator, "routesWithTheirOwnValidator", map[string]bool{
	"GET /api/v2/issues/{key}/events": true,
})

var _ = apitest.AddRows(postCalls, "postCalls", map[string]postCall{
	"POST /api/v1/projects/{key}/delivery-rank": noObject,
	"POST /api/v1/delivery-rank":                noObject,
	"POST /api/v1/settings/new-issue/_test":     noObject,
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]v2CreateCall{
	"POST /api/v2/issues":                     {postCall: postCalls["POST /api/v1/issues"]},
	"PATCH /api/v2/issues/{key}":              {postCall: postCalls["POST /api/v1/issues/{key}/status-change"]},
	"POST /api/v2/issues/{key}/status-writes": {postCall: noObject},
})

var _ = apitest.AppendRows(&callerDaemonMounts, []string{
	"PUT /api/v2/issues/{key}/role-holder-session-set",
	"PUT /api/v2/issues/{key}/role-holder-set",
})

var _ = apitest.AddRows(routeProbeQueriesByModule, "routeProbeQueriesByModule", map[string]func(owned crossProject) map[string]string{
	"issues": func(owned crossProject) map[string]string {
		return map[string]string{
			"GET /api/v2/events/pages": url.Values{"issue": {owned.issue}}.Encode(),
		}
	},
})

var _ = apitest.AddRows(callerWriteRows, "callerWriteRows",
	callerPlainHook("POST /api/v1/settings/new-issue/_test", map[string]any{"label": "", "session": ""}),
)
