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

var (
	BlockGone          = both("BLOCK_GONE", http.StatusGone)
	CapExceeded        = both("CAP_EXCEEDED", http.StatusRequestEntityTooLarge)
	DocNewerContent    = both("DOC_NEWER_CONTENT", http.StatusConflict)
	InternalError      = both("INTERNAL", http.StatusInternalServerError)
	InvalidPointer     = both("INVALID_POINTER", http.StatusBadRequest)
	IssueClosed        = both("ISSUE_CLOSED", http.StatusConflict)
	NotFound           = both("NOT_FOUND", http.StatusNotFound)
	OAuthScopeRequired = both("OAUTH_SCOPE_REQUIRED", http.StatusForbidden)
	ParentConflict     = both("PARENT_STATUS_CONFLICT", http.StatusConflict)
	RequestTooLarge    = both("REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge)
	TargetNotFound     = both("TARGET_NOT_FOUND", http.StatusNotFound)
)
