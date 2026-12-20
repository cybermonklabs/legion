package api

import "net/http"

type routeLayer struct {
	applies func(*apiRoute) bool
	wrap    func(*server, apiRoute, http.HandlerFunc) http.HandlerFunc
	judge   func(*server, string) error
}

var routeLayerTable = []routeLayer{
	{applies: everyRoute, wrap: (*server).gateRouteScopes, judge: (*server).judgeRouteScopes},
}

func everyRoute(*apiRoute) bool { return true }

func (s *server) gateRouteScopes(_ apiRoute, next http.HandlerFunc) http.HandlerFunc { return next }

func routeScopeRefusal(step string) error { return nil }

func (s *server) judgeRouteScopes(step string) error { return routeScopeRefusal(step) }
