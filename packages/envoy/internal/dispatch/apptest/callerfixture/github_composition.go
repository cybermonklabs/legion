//go:build testhooks

package callerfixture

import (
	"context"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func RegisterGitHubRoutes(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
	return apptest.RegisterModules(mux, lifetime, deps)
}

func ComposedTable(hooks bool) []core.ApiRouteForTest {
	return apptest.Table(hooks)
}
