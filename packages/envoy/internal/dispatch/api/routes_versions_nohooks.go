//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (*server) servedDeclarations(declared []core.RegisteredDecl) []core.RegisteredDecl {
	return declared
}

func testHookRoutes(_ core.RouteDecl, atV1 core.ApiRoute) []core.ApiRoute {
	return []core.ApiRoute{atV1}
}
