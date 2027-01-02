//go:build testhooks

package app

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ComposedDepsForTest is what a server over modules is built with.
func ComposedDepsForTest(modules []Module, deps core.Deps) core.Deps {
	return Build(modules, deps).serverDeps()
}

// MountOperationsForTest mounts the operations of modules on mux for the running server of background, each behind the chain that
// chain gives its route in place of the server's.
func MountOperationsForTest(modules []Module, deps core.Deps, background api.Background, mux api.RouteMux, chain func(core.ApiRoute) http.Handler) error {
	composition := Build(modules, deps)
	routes := map[string]core.ApiRoute{}
	for _, composed := range composition.Routes {
		routes[composed.Key()] = composed.Route.Route
	}
	background.Mux = mux
	background.Chain = func(facts routing.OperationFacts) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			route := routes[facts.Huma.Method+" "+facts.Huma.Path]
			route.Handler = humaserve.Handler(route, facts, next)
			return chain(route)
		}
	}
	var operations []routing.Binding
	for _, line := range composition.built {
		operations = append(operations, line.Operations...)
		if line.Background != nil {
			line.Background(&background)
		}
	}
	return mountOperations(background, deps.TestHooks.On(), operations)
}
