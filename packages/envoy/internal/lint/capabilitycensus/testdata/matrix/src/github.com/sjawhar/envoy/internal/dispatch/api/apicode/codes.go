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
	IssueClaimed         = both("ISSUE_CLAIMED", http.StatusConflict)
	IssueClosed          = both("ISSUE_CLOSED", http.StatusConflict)
	OAuthScopeRequired   = both("OAUTH_SCOPE_REQUIRED", http.StatusForbidden)
	ProjectScope         = both("PROJECT_SCOPE", http.StatusForbidden)
)
