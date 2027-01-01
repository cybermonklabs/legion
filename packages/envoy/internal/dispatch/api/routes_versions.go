package api

import (
	"cmp"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	PartPath core.RequestPart = "path"
)

func mountRow(row core.RouteRow) []core.ApiRoute {
	row.ProjectOf = core.ProjectPathOf(row.ProjectOf, row.Pattern)
	routes := make([]core.ApiRoute, 0, 3)
	mount := func(version core.ApiVersion, method, pattern string) {
		mounted := core.ApiRoute{RouteRow: row, Version: version, Columns: true, OfRow: core.RowAddress{Method: row.Method, Pattern: row.Pattern}}
		mounted.Method, mounted.Pattern = method, pattern
		mounted.BodyLimit = row.BodyLimitForAPI()
		if version == core.ApiV1 {
			mounted.Successor = core.Successor{Method: row.Method, Pattern: row.Pattern}
		}
		routes = append(routes, mounted)
	}
	if row.Versions != core.OnlyV2 && row.Versions != core.OnlyInternal {
		mount(core.ApiV1, row.Method, core.VersionPrefix(core.ApiV1)+row.Pattern)
	}
	if row.Versions != core.OnlyInternal {
		mount(core.ApiV2, row.Method, core.VersionPrefix(core.ApiV2)+row.Pattern)
	}
	if row.Versions == core.OnlyInternal || row.Internal.Stated() {
		mount(core.ApiV2, cmp.Or(row.Internal.Method, row.Method), core.InternalPrefix+cmp.Or(row.Internal.Pattern, row.Pattern))
	}
	return routes
}

func servedAt(version core.ApiVersion, routes []core.ApiRoute) []core.ApiRoute {
	return routesWhere(routes, func(route *core.ApiRoute) bool { return route.Version == version && !route.AtInternal() })
}

func servedInternally(routes []core.ApiRoute) []core.ApiRoute {
	return routesWhere(routes, (*core.ApiRoute).AtInternal)
}

func routesWhere(routes []core.ApiRoute, holds func(*core.ApiRoute) bool) []core.ApiRoute {
	count := 0
	for index := range routes {
		if holds(&routes[index]) {
			count++
		}
	}
	served := slices.Grow(routes[:0:0], count)
	for index := range routes {
		if holds(&routes[index]) {
			served = append(served, routes[index])
		}
	}
	return served
}
