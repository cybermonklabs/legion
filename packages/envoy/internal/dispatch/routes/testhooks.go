//go:build testhooks

package routes

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

// MountOn mounts every route New's router serves for the roles of set on mux, the API's by mount,
// and answers the API server's background work, so a mux that keeps what is mounted on it reads
// the server's routes from the mounting itself.
func MountOn(ctx *AppContext, mux routeMux, mount APIMount, set roles.Set) api.Background {
	_, background := mountOn(ctx, mux, mount, set)
	return background
}

// MountWithDepsForTest runs the HTTP route mount over API dependencies already built by a test.
func MountWithDepsForTest(mux routeMux, lifetime context.Context, deps core.Deps, mount APIMount) {
	ctx := &AppContext{
		lifetime: lifetime, apiDeps: deps,
		endedV2: newEndedRoutes(EndedV2Routes), goingV2: newEndedRoutes(goingV2Routes),
	}
	mountOn(ctx, mux, mount, roles.All)
}
