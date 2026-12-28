package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
)

// nestedInput holds a body under a member of its own: an embedded struct a json tag names is no
// promoted field, so the request carries no body string of its own.
type nestedInput struct {
	message `json:"inner"`
}

// deleteNote is a keyed DELETE of a /api/v2 route the rules bind that takes a body and checks
// nothing.
func (s *server) deleteNote(w http.ResponseWriter, r *http.Request) {}

// postNested takes a request whose body is a member of a named member.
func (s *server) postNested(w http.ResponseWriter, r *http.Request) {} // allowed: an embedded struct a json tag names carries no body string

// bodyChecker is the body check a handler calls through an interface.
type bodyChecker interface {
	check(body string) *apiError
}

type sharedChecker struct{}

func (sharedChecker) check(body string) *apiError {
	return blockBoundError(itemblocks.Check("body", body))
}

var checker bodyChecker = sharedChecker{}

// postReply checks its body through an interface.
func (s *server) postReply(w http.ResponseWriter, r *http.Request) {
	_ = checker.check(r.FormValue("body")) // allowed: a call through an interface reaches the method that implements it
}

// postDraft checks its body under a condition.
func (s *server) postDraft(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Draft") == "" {
		_ = blockBoundError(itemblocks.Check("body", r.FormValue("body"))) // allowed: a check under a condition still stands on the route's path
	}
}
