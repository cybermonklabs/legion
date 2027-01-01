//go:build testhooks

package app

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// MountTableForTest is MountAPI over registries in place of the package's: it composes the module
// list, judges it and mounts it as the command does, and answers the server it mounted.
func MountTableForTest(registries core.RouteRegistriesForTest) func(api.RouteMux, context.Context, core.Deps) *api.ServerForTest {
	return func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		table := Modules()
		for index, name := range []string{core.ModuleAPI, core.ModuleV1Legacy} {
			table[index] = Module{Name: name, Build: func(deps core.Deps) Built {
				return Built{Rows: api.RegistryRoutesForTest(deps, registries, name)}
			}}
		}
		var served *api.ServerForTest
		Build(table, deps).mount(mux, lifetime, func(mux api.RouteMux, lifetime context.Context, deps core.Deps) api.Background {
			served = api.RegisterWithForTest(mux, lifetime, deps, registries)
			return api.ServerBackgroundForTest(served)
		})
		return served
	}
}
