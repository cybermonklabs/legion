package api

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	PartPath core.RequestPart = "path"
)

func mountRow(row core.RouteRow) []core.ApiRoute {
	row.ProjectOf = core.ProjectPathOf(row.ProjectOf, row.Pattern)
	versions := []core.ApiVersion{core.ApiV1, core.ApiV2}
	if row.Versions == core.OnlyV2 {
		versions = []core.ApiVersion{core.ApiV2}
	}
	routes := make([]core.ApiRoute, 0, len(versions))
	for _, version := range versions {
		mounted := core.ApiRoute{RouteRow: row, Version: version, Columns: true}
		mounted.Pattern = core.VersionPrefix(version) + row.Pattern
		mounted.BodyLimit = row.BodyLimitForAPI()
		if version == core.ApiV1 {
			mounted.Successor = core.Successor{Method: row.Method, Pattern: row.Pattern}
		}
		routes = append(routes, mounted)
	}
	return routes
}

func testHookRoutes(s *server, hook core.RouteDecl) []core.ApiRoute {
	atV1 := core.V1Route(s.Server, hook)
	atV1.TestHook = true
	atV2 := atV1
	atV2.Pattern = core.TestHookV2Pattern(hook.Pattern)
	atV2.Version = core.ApiV2
	atV1.Successor = core.Successor{Method: hook.Method, Pattern: strings.TrimPrefix(atV2.Pattern, "/api/v2")}
	return []core.ApiRoute{atV1, atV2}
}

func servedAt(version core.ApiVersion, routes []core.ApiRoute) []core.ApiRoute {
	count := 0
	for index := range routes {
		if routes[index].Version == version {
			count++
		}
	}
	served := slices.Grow(routes[:0:0], count)
	for index := range routes {
		if routes[index].Version == version {
			served = append(served, routes[index])
		}
	}
	return served
}
