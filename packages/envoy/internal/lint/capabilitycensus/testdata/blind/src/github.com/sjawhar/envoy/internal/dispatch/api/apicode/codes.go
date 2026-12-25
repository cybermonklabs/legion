// Package apicode stands in for the server's API codes: each declared with its name and status.
package apicode

import "net/http"

type Code struct {
	name   string
	status int
}

func both(name string, status int) Code { return Code{name: name, status: status} }

var (
	ActorSessionMismatch  = both("ACTOR_SESSION_MISMATCH", http.StatusForbidden)
	AlreadyActioned       = both("ALREADY_ACTIONED", http.StatusConflict)
	ArtifactDeleted       = both("ARTIFACT_DELETED", http.StatusGone)
	ArtifactInput         = both("ARTIFACT_INPUT", http.StatusBadRequest)
	ArtifactLinked        = both("ARTIFACT_LINKED", http.StatusBadRequest)
	AssigneeNotAllowed    = both("ASSIGNEE_NOT_ALLOWED", http.StatusBadRequest)
	BrowserSignInRequired = both("BROWSER_SIGN_IN_REQUIRED", http.StatusForbidden)
	CapExceeded           = both("CAP_EXCEEDED", http.StatusBadRequest)
	CheckProvedByCI       = both("CHECK_PROVED_BY_CI", http.StatusConflict)
	InternalError         = both("INTERNAL", http.StatusInternalServerError)
	InvalidIssue          = both("INVALID_ISSUE", http.StatusBadRequest)
	IssueClaimed          = both("ISSUE_CLAIMED", http.StatusConflict)
	IssueClosed           = both("ISSUE_CLOSED", http.StatusConflict)
	LabelsInput           = both("LABELS_INPUT", http.StatusBadRequest)
	NotFound              = both("NOT_FOUND", http.StatusNotFound)
	OAuthScopeRequired    = both("OAUTH_SCOPE_REQUIRED", http.StatusForbidden)
	ParentContended       = both("PARENT_CONTENDED", http.StatusConflict)
	ParentInput           = both("PARENT_INPUT", http.StatusBadRequest)
	PreconditionFailed    = both("PRECONDITION_FAILED", http.StatusConflict)
	ProjectExists         = both("PROJECT_EXISTS", http.StatusConflict)
	ProjectScope          = both("PROJECT_SCOPE", http.StatusForbidden)
	SpecForm              = both("SPEC_FORM", http.StatusConflict)
)
