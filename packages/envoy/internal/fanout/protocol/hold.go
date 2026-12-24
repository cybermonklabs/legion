package protocol

// HoldCause is why a session is held: while any of its causes stands, every copy and marker of the
// session's contexts waits, in source order, and the hold ends when its last cause ends. A cause is
// keyed by the context it names, so the same cause on two contexts of one session is two causes.
type HoldCause string

// HoldUnavailable is the cause the resolver gives a context whose registration it can resolve to
// neither a pair nor unknown (contextstate.ResolveRegistration's unavailable): it stands until the
// context resolves, a registration replaces it, or it resolves unknown.
const HoldUnavailable HoldCause = "unavailable"

// HoldCauses is every cause a session hold carries, one closed list.
var HoldCauses = []HoldCause{HoldUnavailable}
