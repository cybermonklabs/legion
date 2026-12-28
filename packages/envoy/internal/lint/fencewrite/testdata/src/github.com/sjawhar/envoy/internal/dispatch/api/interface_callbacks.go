package api

import "net/http"

type storedAuthorization interface {
	authorizeStoredIssue(http.ResponseWriter, *http.Request, []byte) bool
}

type requestAuthorization interface {
	authorizeClaimKey(http.ResponseWriter, *http.Request) bool
}

type refusedKey interface {
	refuseClaimKey(http.ResponseWriter, *http.Request, error)
}

type routeKey interface {
	patchIssueKeyedRoute(*http.Request) (keyedRoute, bool)
}

type replyReplay interface {
	replayNote(http.ResponseWriter, *http.Request, []byte)
}

type replyReread interface {
	rereadCommentReply(*server, http.ResponseWriter, *http.Request, string)
}

type routeHandler interface {
	postClaim(http.ResponseWriter, *http.Request)
}

var _ = declareRow(func(s *server) routeRow {
	var stored storedAuthorization = s
	var request requestAuthorization = s
	var refuse refusedKey = s
	var keyed routeKey = s
	var replay replyReplay = s
	return routeRow{Method: http.MethodPost, Pattern: "/interface-callbacks", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postClaim, Scope: scopeProject, Versions: onlyV2,
		AuthorizeStoredSuccess: stored.authorizeStoredIssue,
		AuthorizeRequestKey:    request.authorizeClaimKey,
		RefuseKey:              refuse.refuseClaimKey,
		KeyedFor:               keyed.patchIssueKeyedRoute,
		Replay:                 replay.replayNote}
})

var _ = declareRow(func(s *server) routeRow {
	var handler routeHandler = s
	return routeRow{Method: http.MethodPost, Pattern: "/interface-handler", Caller: callerRule{Kind: callerSignedIn}, Handler: handler.postClaim, Scope: scopeProject, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	var reread replyReread
	return routeRow{Method: http.MethodPost, Pattern: "/interface-reread", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postClaim, Scope: scopeProject, Versions: onlyV2,
		Reread: reread.rereadCommentReply}
})
