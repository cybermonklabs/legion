package usecases

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "", Caller: routing.Caller{Kind: routing.CallerNone}, Versions: routing.OnlyV2,
		Sight: routing.SightDeployment,
		Read:  s.DeclaredRead("GET /api/v1"),
		Description: "This index: every /api/v2 route, sorted by path then method; every route is on one page unless the request names a limit (any number; 0 answers the count alone) or an offset. next is the address of the next page or null." +
			" The response uses the list envelope. Its docs member names the skill that guides an agent through the routes, " + requestkit.RouteIndexV2Docs + ".",
		Handler:  requestkit.Of((&Server{Server: s}).Server).GetRouteIndexV2,
		Resource: "routes",
		Kind:     routing.KindCollection,
		List:     routing.ListBounds{Whole: true, Counts: true},
		Orders:   []keyset.Order{requestkit.RouteIndexV2Order},
		Query:    requestkit.RouteIndexV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: requestkit.RouteIndexV2{}},
		Refusals: core.PagedListRefusals(),
	}
})
