package api

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

type server struct {
	*core.Server
	openAPI         ServedOpenAPI
	openAPIInternal ServedOpenAPI
	mux             RouteMux
	operations      map[string]core.ApiRoute
	declared        []MountedRoute
}
