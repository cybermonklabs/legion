// Package api stands in for the server's package api: its route table, as the route reader reads
// one, and its handlers.
package api

import "net/http"

type routeVersions int

const (
	bothVersions routeVersions = iota
	onlyV2
)

type writeScope string

const (
	scopeProject    writeScope = "project"
	scopeSession    writeScope = "session"
	scopeDeployment writeScope = "deployment"
)

type keyedReplay func(w http.ResponseWriter, r *http.Request, stored []byte)

type keyedReread func(s *server, w http.ResponseWriter, r *http.Request, id string)

type routeDecl struct {
	Method     string
	Pattern    string
	Handler    func(*server, http.ResponseWriter, *http.Request)
	TestHook   bool
	WriteClass writeScope
	Caller     callerRule
}

type routeRow struct {
	Method                 string
	Pattern                string
	Handler                http.HandlerFunc
	Versions               routeVersions
	Caller                 callerRule
	Scope                  writeScope
	AuthorizeRequestKey    func(http.ResponseWriter, *http.Request) bool
	AuthorizeStoredSuccess func(http.ResponseWriter, *http.Request, []byte) bool
	Replay                 keyedReplay
	Reread                 keyedReread
	RefuseKey              func(http.ResponseWriter, *http.Request, error)
	KeyedFor               func(*http.Request) (keyedRoute, bool)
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

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/comments", Caller: callerRule{Kind: callerSignedIn}, Handler: (*server).postComment, WriteClass: scopeProject})

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/comments", Caller: callerRule{Kind: callerSignedIn}, Handler: (*server).getComments})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/projects/{key}/legion/fence", Caller: callerRule{Kind: callerFenceRaiser}, Handler: s.putFence, Scope: scopeProject}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/broadcasts", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postBroadcast, Scope: scopeDeployment}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/tokens", Caller: callerRule{Kind: callerPerson}, Handler: (*server).postToken, WriteClass: scopeSession})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/statuses", Caller: callerRule{Kind: callerStatusWriter}, Handler: (*server).postStatus, WriteClass: scopeProject})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/comments/{id}", Caller: callerRule{Kind: callerSignedIn}, Handler: s.putComment, Scope: scopeProject,
		Replay: replayRecovered(s, s.replayComment)}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/notes/{id}", Caller: callerRule{Kind: callerSignedIn}, Handler: s.putNote, Scope: scopeProject, Replay: s.replayNote}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/going-requests", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postGoing, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/sessions", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postSession, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/records", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postRecord, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/derived", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postDerived, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/clocked", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postClocked, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/projects/{key}/default-assignee", Caller: callerRule{Kind: callerSettingsOrController}, Handler: s.putDefaultAssignee,
		Scope: scopeProject}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/lanes", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postLane, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/later", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postLater, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/uploads", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postUpload, Scope: scopeProject, Versions: onlyV2,
		Replay: replayRecovered(s, s.replayUpload(s.replayedUpload))}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/expressed", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postExpressed, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/comments/{id}/replies", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postCommentReply, Scope: scopeProject, Versions: onlyV2,
		Reread: (*server).rereadCommentReply}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/claims", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postClaim, Scope: scopeProject, Versions: onlyV2, RefuseKey: s.refuseClaimKey,
		AuthorizeRequestKey: s.authorizeClaimKey}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPatch, Pattern: "/issues/{key}", Caller: callerRule{Kind: callerSignedIn}, Handler: s.patchIssue, Scope: scopeProject, Versions: onlyV2, KeyedFor: s.patchIssueKeyedRoute,
		AuthorizeStoredSuccess: s.authorizeStoredIssue}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/subscriptions", Caller: callerRule{Kind: callerBrowserSignIn}, Handler: (*server).postSubscription, WriteClass: scopeProject})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/devices", Caller: callerRule{Kind: callerSignedIn}, Handler: (*server).postDevice, WriteClass: scopeProject})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/fenced-claims", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postClaim, Scope: scopeProject, Versions: onlyV2,
		AuthorizeRequestKey: s.authorizeFencedClaim, AuthorizeStoredSuccess: s.authorizeFencedStoredIssue}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unread-claims", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postClaim, Scope: scopeProject, Versions: onlyV2,
		AuthorizeRequestKey:    func(http.ResponseWriter, *http.Request) bool { return true },
		AuthorizeStoredSuccess: func(http.ResponseWriter, *http.Request, []byte) bool { return true }}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/interfaced", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postInterfaced, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/coordination", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postCoordination, Scope: scopeProject, Versions: onlyV2}
})
