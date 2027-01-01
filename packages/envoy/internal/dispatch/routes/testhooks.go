//go:build testhooks

package routes

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

// LoggedPathForTest is the form in which the access log holds a path that no route serves.
func LoggedPathForTest(path string) string { return addressWords().Path(path) }

// MountOn mounts every route New's router serves for the roles of set on mux, the API's by mount,
// and answers the API server's background work, so a mux that keeps what is mounted on it reads
// the server's routes from the mounting itself.
func MountOn(ctx *AppContext, mux api.RouteMux, mount APIMount, set roles.Set) api.Background {
	_, background := mountOn(ctx, mux, mount, set)
	return background
}
