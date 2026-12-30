//go:build testhooks

package api

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *server) testHookRoutesOf(hook core.RouteDecl) []core.ApiRoute {
	if !s.Deps.TestHooks.Enabled {
		return nil
	}
	return testHookRoutes(s, hook)
}

func testHookRoutes(s *server, hook core.RouteDecl) []core.ApiRoute {
	atV1 := v1Route(s, hook)
	atV2 := atV1
	atV2.Pattern = core.TestHookV2Pattern(hook.Pattern)
	atV2.Version = core.ApiV2
	atV1.Successor = core.Successor{Method: hook.Method, Pattern: strings.TrimPrefix(atV2.Pattern, "/api/v2")}
	return []core.ApiRoute{atV1, atV2}
}
