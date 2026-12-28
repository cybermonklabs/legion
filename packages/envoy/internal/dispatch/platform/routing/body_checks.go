package routing

import (
	"encoding/json"
	"net/http"
)

// The server asks a decoded body for each of these interfaces by its methods. They are exported so
// that a check moves with its body: Go matches an unexported method only in the package of the
// interface, so a body that a module declares would compile and be passed over. A body that has one
// asserts it where the body is declared.

// SessionAddressing is a body that names the sessions its write goes into, beyond the one that the
// route's policy names (Policy.SessionPath). A caller whose credential proves one session is refused
// a write into any other (403 SESSION_SCOPE).
type SessionAddressing interface {
	SessionsAddressed(r *http.Request) []string
}

// JSONBodyValidator is a body that refuses what its type alone admits, such as two members that
// exclude each other. It is asked with the bytes of the body once they decode, before the handler.
type JSONBodyValidator interface {
	ValidateJSONBody(body []byte) error
}

// IssueDependencyBody is a body that takes the issues an issue waits for. Its members keep that list
// undecoded, so a body whose list and whose later member both have a wrong type is refused for the
// list, as it would be if the decoder had read both.
type IssueDependencyBody interface {
	DependencyMembers() IssueDependencyMembers
}

// IssueDependencyMembers are the two members that can state the list, and the name that a refusal
// gives the body.
type IssueDependencyMembers struct {
	Needs, BlockedBy json.RawMessage
	Owner            string
}
