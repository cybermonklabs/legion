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

// UnmountedForTest is the server that build gives for deps with the routes of modules. Huma serves an
// operation only on a mounted server, so each operation in the table of this one has its module's
// handler as a row has its own, without the layers of the server.
func UnmountedForTest(modules []Module, deps core.Deps, build func(core.Deps) *api.ServerForTest) *api.ServerForTest {
	composition := Build(modules, deps)
	served := build(composition.serverDeps())
	handlers := map[string]http.Handler{}
	background := api.ServerBackgroundForTest(served)
	background.Mux = http.NewServeMux()
	background.Chain = func(facts routing.OperationFacts) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			handlers[facts.Huma.Method+" "+facts.Huma.Path] = next
			return next
		}
	}
	for _, line := range composition.built {
		if err := mountOperations(background, deps.TestHooks.On(), line.Operations); err != nil {
			panic("app.UnmountedForTest: an operation cannot be served: " + err.Error())
		}
		if line.Background != nil {
			line.Background(&background)
		}
	}
	for index := range served.Deps.Routes {
		route := &served.Deps.Routes[index]
		if next := handlers[route.Method()+" "+route.Pattern()]; next != nil {
			route.Route.Handler = api.ServerWithRequestValueForTest(served, humaserve.Handler(route.Route, route.Binding.Facts(), next))
		}
	}
	return served
}
