// Package api stands in for the server's package api: its route table, as the route reader reads
// one, and its handlers.
package api

import "net/http"

type routeVersions int

const (
	bothVersions routeVersions = iota
	onlyV2
)

type routeScopeSet []string

type writeScope string

const (
	scopeProject    writeScope = "project"
	scopeSession    writeScope = "session"
	scopeDeployment writeScope = "deployment"
)

type recoveryFactory = func(*server) recoveryRoute

type routeDecl struct {
	Method      string
	Pattern     string
	Handler     func(*server, http.ResponseWriter, *http.Request)
	TestHook    bool
	OAuthScopes routeScopeSet
	Recovery    recoveryFactory
	WriteClass  writeScope
}

type routeRow struct {
	Method      string
	Pattern     string
	Handler     http.HandlerFunc
	Versions    routeVersions
	OAuthScopes routeScopeSet
	Scope       writeScope
	Recovery    recoveryRoute
	RaisesFence bool
}

var routeRegistry []routeDecl

func declareRoute(route routeDecl) routeDecl {
	routeRegistry = append(routeRegistry, route)
	return route
}

var rowRegistry []func(*server) routeRow

func declareRow(row func(*server) routeRow) bool {
	rowRegistry = append(rowRegistry, row)
	return true
}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/comments", Handler: (*server).postComment, WriteClass: scopeProject})

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/comments", Handler: (*server).getComments})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/projects/{key}/legion/fence", Handler: s.putFence, Scope: scopeProject, RaisesFence: true}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/broadcasts", Handler: s.postBroadcast, Scope: scopeDeployment}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/tokens", Handler: (*server).postToken, OAuthScopes: routeScopeSet{"person"}, WriteClass: scopeSession})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/statuses", Handler: (*server).postStatus, OAuthScopes: routeScopeSet{"legion-status"}, WriteClass: scopeProject})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/comments/{id}", Scope: scopeProject,
		Recovery: bindRecoveryRoute(recoveryHandle[commentPoint]{}, s.createComment, s.replayComment, nil)}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/notes/{id}", Scope: scopeProject, Recovery: bindRecoveryRoute(recoveryHandle[notePoint]{}, s.createNote, s.replayNote, nil)}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/going-requests", Handler: s.postGoing, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sessions", Handler: s.postSession, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/records", Handler: s.postRecord, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/derived", Handler: s.postDerived, Scope: scopeProject, Versions: onlyV2}
})
