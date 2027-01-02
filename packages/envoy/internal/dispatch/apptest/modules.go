//go:build testhooks

package apptest

import (
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RenderedOpenAPI is app.RenderOpenAPI, rendered once for a test binary, whose tests read the
// documents many times.
var RenderedOpenAPI = sync.OnceValues(app.RenderOpenAPI)

// Serving is a module named name that serves bindings alone.
func Serving(name string, bindings ...routing.Binding) app.Module {
	served := make([]routing.Binding, len(bindings))
	for index, binding := range bindings {
		served[index] = binding
		if versions := binding.Facts().Policy.Versions; versions != routing.OnlyV2 && versions != routing.OnlyInternal {
			served[index] = binding.AtServedAddress()
		}
	}
	return app.Module{Name: name, Build: func(core.Deps) app.Built { return app.Built{Operations: served} }}
}

// Replacing is the module list with bindings, operations of module scratch, in the place of rows,
// rows of package api by their method and pattern: the server served the address of each binding before.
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
	served := make([]routing.Binding, len(bindings))
	for index, binding := range bindings {
		served[index] = binding.AtServedAddress()
	}
	return append(modules, Serving("scratch", served...))
}
