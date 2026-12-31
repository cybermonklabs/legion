//go:build testhooks

package apptest

import (
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RenderedOpenAPI is app.RenderOpenAPI, rendered once for a test binary, whose tests read the
// documents many times.
var RenderedOpenAPI = sync.OnceValues(app.RenderOpenAPI)

// Serving is a module named name that serves bindings alone.
func Serving(name string, bindings ...routing.Binding) app.Module {
	return app.Module{Name: name, Build: func(core.Deps) app.Built { return app.Built{Operations: bindings} }}
}

// Replacing is the module list with bindings, operations of module scratch, in the place of rows,
// rows of package api by their method and pattern.
func Replacing(bindings []routing.Binding, rows ...string) []app.Module {
	modules := app.Modules()
	whole := modules[0].Build
	modules[0].Build = func(deps core.Deps) app.Built {
		built := whole(deps)
		built.Rows = slices.DeleteFunc(built.Rows, func(route core.Route) bool {
			return slices.Contains(rows, route.Method()+" "+route.Pattern())
		})
		return built
	}
	return append(modules, Serving("scratch", bindings...))
}

// Composed is the routes that modules compose for a server with no dependencies, failing the test on
// a fault of the composition.
func Composed(t testing.TB, modules []app.Module) []core.Route {
	t.Helper()
	composition := app.Build(modules, core.Deps{})
	if len(composition.Faults) > 0 {
		t.Fatalf("the composition refused the modules: %s", strings.Join(composition.Faults, "; "))
	}
	routes := make([]core.Route, len(composition.Routes))
	for index, route := range composition.Routes {
		routes[index] = route.Route
	}
	return routes
}
