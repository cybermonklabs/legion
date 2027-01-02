//go:build testhooks

package app

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// MountForTest is MountAPI, answering the server it mounted.
func MountForTest(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
	return Build(modules, deps).MountForTest(mux, lifetime)
}

// MountForTest is Mount, answering the registered server, whose own state a test rig reads.
func (c Composition) MountForTest(mux api.RouteMux, lifetime context.Context) *api.ServerForTest {
	var served *api.ServerForTest
	c.mount(mux, lifetime, func(mux api.RouteMux, lifetime context.Context, deps core.Deps) api.Background {
		served = api.RegisterWithForTest(mux, lifetime, deps, core.PackageRegistries())
		return api.ServerBackgroundForTest(served)
	})
	return served
}
