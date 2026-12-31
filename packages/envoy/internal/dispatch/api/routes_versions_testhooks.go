//go:build testhooks

package api

import (
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *server) servedDeclarations() []core.RegisteredDecl {
	return slices.DeleteFunc(s.Registries().SortedDeclarations(), func(declaration core.RegisteredDecl) bool {
		return declaration.Decl.TestHook && !s.Deps.TestHooks.Enabled
	})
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
