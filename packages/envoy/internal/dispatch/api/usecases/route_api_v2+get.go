package usecases

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "", Caller: routing.Caller{Kind: routing.CallerNone}, Versions: routing.OnlyV2,
		Sight: routing.SightDeployment,
		Read:  s.DeclaredRead("GET /api/v1"),
		Description: "This index: every /api/v2 route, sorted by path then method; every route is on one page unless the request names a limit (any of 1 or more) or an offset." +
			" The response uses the list envelope. Its docs member names the skill that guides an agent through the routes, " + requestkit.RouteIndexV2Docs + ".",
		Handler:  requestkit.Of((&Server{Server: s}).Server).GetRouteIndexV2,
		Resource: "routes",
		Kind:     routing.KindCollection,
		List:     routing.ListBounds{Whole: true},
		Query:    requestkit.RouteIndexV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: requestkit.RouteIndexV2{}},
		Refusals: core.ListRefusals(),
	}
})
