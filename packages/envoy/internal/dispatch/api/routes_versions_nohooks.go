//go:build !testhooks

package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (s *server) servedDeclarations() []core.RegisteredDecl {
	return s.Registries().SortedDeclarations()
}

func testHookRoutes(*server, core.RouteDecl) []core.ApiRoute { return nil }
