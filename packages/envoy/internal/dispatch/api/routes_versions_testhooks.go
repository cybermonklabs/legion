//go:build testhooks

package api

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *server) servedDeclarations() []core.RegisteredDecl {
	return slices.DeleteFunc(s.Registries().SortedDeclarations(), func(declaration core.RegisteredDecl) bool {
		return declaration.Decl.TestHook.Marked() && !s.Deps.TestHooks.Enabled
	})
}

func testHookRoutes(s *server, hook core.RouteDecl) []core.ApiRoute {
	atV1 := core.V1Route(s.Server, hook)
	atV1.TestHook = true
	atV2 := atV1
	atV2.Pattern = routing.TestHookV2Pattern(hook.Pattern)
	atV2.Version = core.ApiV2
	atV1.Successor = core.Successor{Method: hook.Method, Pattern: strings.TrimPrefix(atV2.Pattern, "/api/v2")}
	return []core.ApiRoute{atV1, atV2}
}
