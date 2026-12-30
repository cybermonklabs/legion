//go:build testhooks

package routes_test

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func registerGitHubRoutes(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
	return apptest.RegisterModules(mux, lifetime, deps)
}

func composedTable(hooks bool) []core.ApiRouteForTest {
	return apptest.Table(hooks)
}
