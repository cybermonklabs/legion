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

type keyedReplay func(w http.ResponseWriter, r *http.Request, stored []byte)

type keyedReread func(s *server, w http.ResponseWriter, r *http.Request, id string)

type routeDecl struct {
	Method      string
	Pattern     string
	Handler     func(*server, http.ResponseWriter, *http.Request)
	TestHook    bool
	OAuthScopes routeScopeSet
	WriteClass  writeScope
	Auth        routeAuth
}

type routeRow struct {
	Method                 string
	Pattern                string
	Handler                http.HandlerFunc
	Versions               routeVersions
	OAuthScopes            routeScopeSet
	OAuthAlternative       scopeRule
	Scope                  writeScope
	AuthorizeRequestKey    func(http.ResponseWriter, *http.Request) bool
	AuthorizeStoredSuccess func(http.ResponseWriter, *http.Request, []byte) bool
	Replay                 keyedReplay
	Reread                 keyedReread
	RefuseKey              func(http.ResponseWriter, *http.Request, error)
	KeyedFor               func(*http.Request) (keyedRoute, bool)
	RaisesFence            bool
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
	return routeRow{Method: http.MethodPut, Pattern: "/comments/{id}", Handler: s.putComment, Scope: scopeProject,
		Replay: replayRecovered(s, s.replayComment)}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/notes/{id}", Handler: s.putNote, Scope: scopeProject, Replay: s.replayNote}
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

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/clocked", Handler: s.postClocked, Scope: scopeProject, Versions: onlyV2}
})

// scopeRule is a rule a route names beside its OAuth scopes. The scope gate lets a credential that
// proves its session, as a Legion daemon's does, past the scopes of a route that names
// controllerRule, whose own gate runs inside the fence's wrapper.
type scopeRule uint8

const (
	noScopeRule scopeRule = iota
	controllerRule
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/projects/{key}/default-assignee", Handler: s.putDefaultAssignee,
		OAuthScopes: routeScopeSet{"settings"}, OAuthAlternative: controllerRule, Scope: scopeProject}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/lanes", Handler: s.postLane, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/later", Handler: s.postLater, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/uploads", Handler: s.postUpload, Scope: scopeProject, Versions: onlyV2,
		Replay: replayRecovered(s, s.replayUpload(s.replayedUpload))}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/expressed", Handler: s.postExpressed, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/comments/{id}/replies", Handler: s.postCommentReply, Scope: scopeProject, Versions: onlyV2,
		Reread: (*server).rereadCommentReply}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/claims", Handler: s.postClaim, Scope: scopeProject, Versions: onlyV2, RefuseKey: s.refuseClaimKey,
		AuthorizeRequestKey: s.authorizeClaimKey}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPatch, Pattern: "/issues/{key}", Handler: s.patchIssue, Scope: scopeProject, Versions: onlyV2, KeyedFor: s.patchIssueKeyedRoute,
		AuthorizeStoredSuccess: s.authorizeStoredIssue}
})

type routeAuth string

const (
	authAny     routeAuth = "any"
	authBrowser routeAuth = "browser"
)

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/subscriptions", Handler: (*server).postSubscription, WriteClass: scopeProject, Auth: authBrowser})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/devices", Handler: (*server).postDevice, WriteClass: scopeProject, Auth: authAny})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/fenced-claims", Handler: s.postClaim, Scope: scopeProject, Versions: onlyV2,
		AuthorizeRequestKey: s.authorizeFencedClaim, AuthorizeStoredSuccess: s.authorizeFencedStoredIssue}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread-claims", Handler: s.postClaim, Scope: scopeProject, Versions: onlyV2,
		AuthorizeRequestKey:    func(http.ResponseWriter, *http.Request) bool { return true },
		AuthorizeStoredSuccess: func(http.ResponseWriter, *http.Request, []byte) bool { return true }}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/interfaced", Handler: s.postInterfaced, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/coordination", Handler: s.postCoordination, Scope: scopeProject, Versions: onlyV2}
})
