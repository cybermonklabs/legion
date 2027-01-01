//go:build testhooks

package app

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// MountForTest is MountAPI, answering the server it mounted.
func MountForTest(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
	return api.RegisterForTest(mux, lifetime, composedDeps(modules, deps))
}
