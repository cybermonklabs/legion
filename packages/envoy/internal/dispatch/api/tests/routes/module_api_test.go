//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = apitest.AppendRows(&callerWholeMounts, "callerWholeMounts", apitest.Itself, []string{
	// A credential that holds no scope, and a session's own token, are held to what the request names.
	"PATCH /api/v2/me/marks",
})

var _ = apitest.AddRows(routeCacheControls, "routeCacheControls", map[string]string{
	"GET /api/internal/openapi": openAPICacheControl,
	"GET /api/v2/openapi":       openAPICacheControl,
})

var _ = apitest.AddRows(routesWithTheirOwnValidator, "routesWithTheirOwnValidator", map[string]bool{
	"GET /api/v2/me/inbox": true,
})

var _ = callerRequestRows.Add("callerRequestRows", map[string]callerRequest{
	http.MethodGet + " " + core.LiveSocketPatternForTest: func(_ *testing.T, w *callerWorld, m callerMount) func(t *testing.T) callerBuilt {
		return w.readsBuild(m, func(*testing.T) callerSend {
			return callerSend{method: http.MethodGet, target: core.LiveSocketPatternForTest + "?" + contracts.LiveSocketWebBuildParam + "=dev"}
		})
	},
})

var _ = apitest.AddRows(tourRefusals, "tourRefusals", map[string][]testserver.TourRefusal{
	"GET /api/v2/me/threads": {
		{Name: "an after outside the dismissed threads", Change: refusalQuery("after", "1"), Code: apicode.InvalidQuery},
	},
	"GET /api/v2/events": {
		{Name: "ids naming more than 50 events", Change: refusalQuery("ids", eventIDsPastCap()), Code: apicode.CapExceeded},
	},
	"PATCH /api/v2/me/marks": {
		{Name: "a mark whose members are not its kind's", Change: refusalBody("items", []map[string]any{{"kind": "issue", "id": "TOUR-1", "pinned": "yes"}}), Code: apicode.InvalidJSON},
	},
})
