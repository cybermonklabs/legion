// Package api stands in for the server's package api: routeLayers wraps a route's handler in a
// stop and three wrappers, a request meeting gateRouteScopes first and withinSeenDocument last.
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
		handler = varyOnAsks(handler)
	}
	handler = s.gateV2Authorities(handler)
	handler = s.gateRouteScopes(handler)
	return handler
}

func (s *server) withinSeenDocument(next http.HandlerFunc) http.HandlerFunc { return next }

func varyOnAsks(next http.HandlerFunc) http.HandlerFunc { return next }

func (s *server) gateV2Authorities(next http.HandlerFunc) http.HandlerFunc { return next }

func (s *server) gateRouteScopes(next http.HandlerFunc) http.HandlerFunc { return next }
