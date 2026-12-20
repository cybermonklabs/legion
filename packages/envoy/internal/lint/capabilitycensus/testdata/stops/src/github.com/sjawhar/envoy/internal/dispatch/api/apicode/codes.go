// Package apicode stands in for the server's API codes.
package apicode

import "net/http"

type Code struct {
	name   string
	status int
}

func both(name string, status int) Code { return Code{name: name, status: status} }

var (
	ActorSessionMismatch = both("ACTOR_SESSION_MISMATCH", http.StatusForbidden)
	InvalidBody          = both("INVALID_BODY", http.StatusBadRequest)
	InternalError        = both("INTERNAL", http.StatusInternalServerError)
	IssueClosed          = both("ISSUE_CLOSED", http.StatusConflict)
	OAuthScopeRequired   = both("OAUTH_SCOPE_REQUIRED", http.StatusForbidden)
	ParentContended      = both("PARENT_CONTENDED", http.StatusConflict)
	PreconditionFailed   = both("PRECONDITION_FAILED", http.StatusConflict)
	ProjectExists        = both("PROJECT_EXISTS", http.StatusConflict)
	ProjectScope         = both("PROJECT_SCOPE", http.StatusForbidden)
	RequestTooLarge      = both("REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge)
)
