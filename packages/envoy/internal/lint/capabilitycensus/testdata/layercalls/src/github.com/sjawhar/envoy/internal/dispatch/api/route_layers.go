package api

import "net/http"

// routeLayer is one layer a route's handler runs inside: whether it applies to a route, the
// wrapper routeLayers puts around the handler, and the judge judgeStep runs in its place.
type routeLayer struct {
	applies func(*apiRoute) bool
	wrap    func(*server, apiRoute, http.HandlerFunc) http.HandlerFunc
	judge   func(*server, string) error
}

// routeLayerTable is every layer, outermost first: one that refuses nothing.
var routeLayerTable = []routeLayer{
	{applies: everyRoute, wrap: (*server).wrapPlain, judge: (*server).judgesNothing},
}

// everyRoute applies a layer to every route.
func everyRoute(route *apiRoute) bool { return true }

// wrapPlain wraps a handler in nothing.
func (s *server) wrapPlain(route apiRoute, next http.HandlerFunc) http.HandlerFunc { return next }

// judgesNothing is the judge of a layer that refuses nothing.
func (s *server) judgesNothing(input string) error { return nil }
