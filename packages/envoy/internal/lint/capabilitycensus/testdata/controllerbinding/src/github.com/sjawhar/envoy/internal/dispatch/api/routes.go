package api

import "net/http"

type scopeRule uint8

const (
	noScopeRule scopeRule = iota
	controllerRule
)

type authorityRule struct {
	Alternative scopeRule
}

type routeVersions int

const (
	bothVersions routeVersions = iota
	onlyV2
)

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

func declareRoute(route routeDecl) routeDecl { return route }

type routeRow struct {
	Method           string
	Pattern          string
	Handler          http.HandlerFunc
	Versions         routeVersions
	OAuthAlternative scopeRule
	Authorities      []authorityRule
}

func declareRow(row func(*server) routeRow) bool { return true }

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/controller-binding/route", Handler: s.settings, Versions: onlyV2, OAuthAlternative: controllerRule}
})

var fieldController = authorityRule{Alternative: controllerRule}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPatch, Pattern: "/controller-binding/authority", Handler: s.settings, Versions: onlyV2, Authorities: []authorityRule{fieldController}}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/controller-binding/publish", Handler: s.publishController, Versions: onlyV2}
})

func (s *server) routeLayers(route apiRoute) http.HandlerFunc { return route.Handler }

func (*server) judgeStep() {}

type apiRoute struct{ Handler http.HandlerFunc }
