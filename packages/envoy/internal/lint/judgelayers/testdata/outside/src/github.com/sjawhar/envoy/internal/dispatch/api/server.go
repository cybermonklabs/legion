// Package api stands in for the server's package api: routeLayers wraps a route's handler in the
// rows of routeLayerTable, then in one layer more by an assignment and another in its return.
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
	handler = s.refuseNewThing(handler) // want `^judgelayers: routeLayers assigns handler from s\.refuseNewThing\(handler\), which is no row's wrap in routeLayerTable's loop: make the layer a row of routeLayerTable$`
	return s.varyOnNewThing(handler)    // want `^judgelayers: routeLayers returns s\.varyOnNewThing\(handler\), not the handler routeLayerTable's loop wrapped: make the layer a row of routeLayerTable$`
}

func (s *server) refuseNewThing(next http.HandlerFunc) http.HandlerFunc { return next }

func (s *server) varyOnNewThing(next http.HandlerFunc) http.HandlerFunc { return next }
