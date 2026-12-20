// Package api stands in for the server's package api: routeLayers wraps a route's handler in each
// row of routeLayerTable that applies to it, from the last row out, and in nothing else.
package api

import "net/http"

type server struct{}

type apiRoute struct {
	Handler http.HandlerFunc
	Asks    bool
}

func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	handler := route.Handler
	for i := len(routeLayerTable) - 1; i >= 0; i-- {
		layer := routeLayerTable[i]
		if layer.applies(&route) {
			handler = layer.wrap(s, route, handler)
		}
	}
	return handler
}
