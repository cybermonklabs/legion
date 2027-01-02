//go:build testhooks

package app

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// MountTableForTest is MountAPI over registries in place of the package's: it composes the module
// list and beside, judges them and mounts them as the command does, and answers the server it mounted.
func MountTableForTest(registries core.RouteRegistriesForTest, beside ...Module) func(api.RouteMux, context.Context, core.Deps) *api.ServerForTest {
	return func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		var served *api.ServerForTest
		Build(append(ModulesForTest(registries), beside...), deps).mount(mux, lifetime, func(mux api.RouteMux, lifetime context.Context, deps core.Deps) api.Background {
			served = api.RegisterWithForTest(mux, lifetime, deps, registries)
			return api.ServerBackgroundForTest(served)
		})
		return served
	}
}

// ModulesForTest is the module list with registries in place of package api's own.
func ModulesForTest(registries core.RouteRegistriesForTest) []Module {
	table := Modules()
	for index, name := range []string{core.ModuleAPI, core.ModuleV1Legacy} {
		table[index] = Module{Name: name, Build: rowsOf(func(deps core.Deps) []core.Route {
			return api.RegistryRoutesForTest(deps, registries, name)
		})}
	}
	return table
}
