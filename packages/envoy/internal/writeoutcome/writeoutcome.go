// Package writeoutcome judges the outcome of one call of the envoy command to the listener or to
// the agent socket, for the listener client and the socket client alike. It imports only the
// standard library.
package writeoutcome

// Refusal is the write permit's refusal of one attempt, made before any byte of the attempt went
// out: the attempt sent nothing, it is not tried again, and when an earlier attempt of the same
// write ended unknown the write stays unknown. Code is the refusal's stable code (for example
// SESSION_CHANGED or turn_over), which the caller's problem carries; Status is the HTTP status of
// the socket's refusal (409 for turn_over), or 0 when the refusal has none; Err is the permit's own
// error, which Unwrap gives. A transport returns it from RoundTrip, and the client finds it with
// errors.As through the errors that wrap it.
type Refusal struct {
	Code   string
	Status int
	Err    error
}

func (r *Refusal) Error() string {
	if r.Err != nil {
		return r.Err.Error()
	}
	return "the write permit refused the attempt: " + r.Code
}

// Unwrap gives the permit's own error.
func (r *Refusal) Unwrap() error { return r.Err }
