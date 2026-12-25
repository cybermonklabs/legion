// Package apicode stands in for the server's API codes.
package apicode

import "net/http"

type Code struct {
	name   string
	status int
}

func both(name string, status int) Code { return Code{name: name, status: status} }

// Status answers the code's HTTP status.
func (c Code) Status() int { return c.status }

// IsZero reports whether c names no code.
func (c Code) IsZero() bool { return c.name == "" }

var (
	ActorSessionMismatch = both("ACTOR_SESSION_MISMATCH", http.StatusForbidden)
	AnchorMissing        = both("ANCHOR_MISSING", http.StatusConflict)
	DocSchema            = both("DOC_SCHEMA", http.StatusConflict)
	DocumentRetired      = both("DOCUMENT_RETIRED", http.StatusConflict)
	InvalidBody          = both("INVALID_BODY", http.StatusBadRequest)
	InternalError        = both("INTERNAL", http.StatusInternalServerError)
	IssueClaimed         = both("ISSUE_CLAIMED", http.StatusConflict)
	IssueClosed          = both("ISSUE_CLOSED", http.StatusConflict)
	NotFound             = both("NOT_FOUND", http.StatusNotFound)
	OAuthScopeRequired   = both("OAUTH_SCOPE_REQUIRED", http.StatusForbidden)
	ParentContended      = both("PARENT_CONTENDED", http.StatusConflict)
	PreconditionFailed   = both("PRECONDITION_FAILED", http.StatusConflict)
	ProjectExists        = both("PROJECT_EXISTS", http.StatusConflict)
	ProjectScope         = both("PROJECT_SCOPE", http.StatusForbidden)
	RequestTooLarge      = both("REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge)
	StepRefused          = both("STEP_REFUSED", http.StatusConflict)
	TargetNotFound       = both("TARGET_NOT_FOUND", http.StatusNotFound)
)
