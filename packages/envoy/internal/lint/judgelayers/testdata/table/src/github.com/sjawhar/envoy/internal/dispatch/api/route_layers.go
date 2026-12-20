package api

import "net/http"

type routeLayer struct {
	applies func(*apiRoute) bool
	wrap    func(*server, apiRoute, http.HandlerFunc) http.HandlerFunc
	judge   func(*server, string) error
}

var routeLayerTable = []routeLayer{
	{applies: everyRoute, wrap: (*server).gateRouteScopes, judge: (*server).judgeRouteScopes},
	{applies: routeAsks, wrap: (*server).varyOnAsksLayer, judge: (*server).judgesNothing},
}

func everyRoute(*apiRoute) bool { return true }

func routeAsks(route *apiRoute) bool { return route.Asks }

func (s *server) gateRouteScopes(_ apiRoute, next http.HandlerFunc) http.HandlerFunc { return next }

func (s *server) varyOnAsksLayer(_ apiRoute, next http.HandlerFunc) http.HandlerFunc { return next }

func routeScopeRefusal(step string) error { return nil }

func (s *server) judgeRouteScopes(step string) error { return routeScopeRefusal(step) }

func (s *server) judgesNothing(string) error { return nil }
