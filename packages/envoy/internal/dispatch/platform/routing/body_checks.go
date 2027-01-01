package routing

import "net/http"

// The server asks a decoded body for each of these interfaces by its methods. They are exported so
// that a check moves with its body: Go matches an unexported method only in the package of the
// interface, so a body that a module declares would compile and be passed over. A body that has one
// asserts it where the body is declared.

// SessionAddressing is a body that names the sessions its write goes into, beyond the session
// path parameter declared by the route. A caller whose credential proves one session is refused
// a write into any other (403 SESSION_SCOPE).
type SessionAddressing interface {
	SessionsAddressed(r *http.Request) []string
}

// JSONBodyValidator is a body that refuses what its type alone admits, such as two members that
// exclude each other. It is asked with the bytes of the body once they decode, before the handler.
// It returns nil to accept the body or the server's coded refusal to reject it.
// An arbitrary error is a server fault and answers 500.
type JSONBodyValidator interface {
	ValidateJSONBody(body []byte) error
}

// JSONBodyBounder is a body with a member that takes fewer bytes than its route reads. It is asked
// before the body decodes, with the bytes that were read, which are cut where the body is longer than
// the route's bound. It returns nil to leave the body to that bound, or the server's coded refusal.
type JSONBodyBounder interface {
	JSONBodyBound(read []byte) error
}

// JSONFaultNamer is a body that can know of an earlier fault than the one its decode failed with, in
// a member that it keeps undecoded. It gives the fault to refuse the body for, which is decodeErr
// where it knows of no earlier one. The refusal is 400 INVALID_JSON either way, and its text differs.
type JSONFaultNamer interface {
	FirstJSONFault(body []byte, decodeErr error) error
}
