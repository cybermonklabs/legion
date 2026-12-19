// Package api stands in for the server's package api: routeLayers wraps a route's handler in a
// stop, three wrappers and one more the census holds no row for.
package api

import "net/http"

type server struct{}

type apiRoute struct {
	Handler http.HandlerFunc
	Asks    bool
}

func (s *server) routeLayers(route apiRoute) http.HandlerFunc {
	handler := s.withinSeenDocument(route.Handler)
	if route.Asks {
		handler = varyOnAsks(handler) // want `judgelayers: judgelayers.LayerPredicates holds varyOnAsks as a stop with no reason`
	}
	handler = s.gateV2Authorities(handler)
	handler = s.gateRouteScopes(handler)
	handler = s.refuseNewThing(handler) // want `judgelayers: routeLayers applies refuseNewThing, which judgelayers.LayerPredicates holds no row for`
	return handler
}

func (s *server) withinSeenDocument(next http.HandlerFunc) http.HandlerFunc { return next }

func varyOnAsks(next http.HandlerFunc) http.HandlerFunc { return next }

func (s *server) gateV2Authorities(next http.HandlerFunc) http.HandlerFunc { return next }

func (s *server) gateRouteScopes(next http.HandlerFunc) http.HandlerFunc { return next }

func (s *server) refuseNewThing(next http.HandlerFunc) http.HandlerFunc { return next }
