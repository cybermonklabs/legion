//go:build testhooks

package routes_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// A credential that holds no scope, and a session's own token, are held to what the request names.
	"PATCH /api/v2/me/marks",
	// It admits a token that reports results, and no other caller.
	"POST /api/v2/projects/{key}/test-reports",
})

var _ = apitest.AddRows(v2CreateCalls, "v2CreateCalls", map[string]createCall{
	"POST /api/v2/projects/{key}/test-reports": {postCall: noObject},
})

var _ = apitest.AddRows(callerUnadmitted, "callerUnadmitted", map[string]string{
	"POST /api/v2/projects/{key}/test-reports": "a test report is taken only from the results token of the publisher job that the repository's settings name, " +
		"and the worlds' one results token is of a job that records results at /results; tests/checks/test_reports_test.go makes the admitted call",
})

var _ = apitest.AddRows(routeCacheControls, "routeCacheControls", map[string]string{
	"GET /api/internal/openapi": openAPICacheControl,
	"GET /api/v2/openapi":       openAPICacheControl,
})

var _ = apitest.AddRows(routesWithTheirOwnValidator, "routesWithTheirOwnValidator", map[string]bool{
	"GET /api/v2/me/inbox": true,
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/me/threads": {
		{Name: "an after outside the dismissed threads", Change: refusalQuery("after", "1"), Code: apicode.InvalidQuery},
	},
	"PATCH /api/v2/me/marks": {
		{Name: "a mark whose members are not its kind's", Change: refusalBody("items", []map[string]any{{"kind": "issue", "id": "TOUR-1", "pinned": "yes"}}), Code: apicode.InvalidJSON},
	},
})
