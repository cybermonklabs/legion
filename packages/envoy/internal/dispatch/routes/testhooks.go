//go:build testhooks

package routes

import (
	"github.com/sjawhar/envoy/dispatchsettings/roles"
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// LoggedPathsForTest answers the form in which a server of the routes declared logs a path that no route serves.
func LoggedPathsForTest(declared []api.MountedRoute) func(path string) string {
	r := newRouter(&AppContext{})
	r.declared = declared
	return r.addressWords().Path
}

// MountOn mounts every route New's router serves for the roles of set on mux, the API's by mount,
// and answers the API server's background work, so a mux that keeps what is mounted on it reads
// the server's routes from the mounting itself.
func MountOn(ctx *AppContext, mux routeMux, mount APIMount, set roles.Set) api.Background {
	_, background := mountOn(ctx, mux, mount, set)
	return background
}
