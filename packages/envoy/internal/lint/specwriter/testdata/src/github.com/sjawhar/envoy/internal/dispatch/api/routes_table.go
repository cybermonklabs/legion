// Package api stands in for the server's package api: its route table, as the route reader reads
// one, and its handlers. Its routes are the planted ones of the deleted control
// TestTheSpecWriterGuardSeesAPlantedWriter, at this table's patterns.
package api

import "net/http"

type routeVersions int

const (
	bothVersions routeVersions = iota
	onlyV2
)

type routeScopeSet []string

// scopePerson is the scope of a credential that acts as its person (model.ScopePerson).
const scopePerson = "person"

type routeDecl struct {
	Method      string
	Pattern     string
	Handler     func(*server, http.ResponseWriter, *http.Request)
	OAuthScopes routeScopeSet
}

type routeRow struct {
	Method   string
	Pattern  string
	Handler  http.HandlerFunc
	Versions routeVersions
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow(row func(*server) routeRow) bool { return true }

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/unchecked", Handler: (*server).writeUnchecked})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/through-docs", Handler: (*server).writeThroughDocs})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/checked", Handler: (*server).writeChecked})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/person", Handler: (*server).writeUnchecked, OAuthScopes: routeScopeSet{scopePerson}})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/asks", Handler: (*server).writeChecked})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/comments", Handler: (*server).writeUnchecked})

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/read", Handler: (*server).read})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/nothing", Handler: (*server).read})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodGet, Pattern: "", Handler: s.getRouteIndexV2, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/publish", Handler: s.publish}
})
