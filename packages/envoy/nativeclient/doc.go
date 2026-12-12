// Package nativeclient is Envoy's native session library on nats.go: the Go library through which
// a session connects to NATS directly in the session account, takes only the frames that pass the
// frame-acceptance rule, reads what it missed through the catch-up service, hands each message to
// its host with its verified origin, dead-letters each copy it refuses permanently, and commits
// each receipt to the context's position in envoy_session_positions. For each role the session
// holds, it reads the role's mailboxes in stored order, shows the host each gap in them, and sends
// the role service each role receipt, one at a time, a refused role copy's as a refusal receipt,
// whose dead letter the role service stores. It moves the session from one context to another in
// the scope change's order, and retires every context when the session itself ends.
//
// Its core is Machine, the client state machine of a session's native contexts. The machine does
// no I/O: whatever drives it feeds it Inputs, each stamped with the moment it happened, and carries
// out the Effects it returns, so a session's NATS connection and a test that replays the
// delivery-promise model's traces drive the same rules.
//
// Start runs a Session, the machine on a real NATS connection for each of the session's contexts,
// dialled through natsdial with the context's reply prefix as its inbox prefix. Each connection
// subscribes only the context's live subject, the session's agent-stream control subject and the
// context's reply prefix. One goroutine owns the machine: every message, answer, timer and host
// answer becomes an Input stamped on the session's Clock, and the effects run in order, a request
// going out on a reply token of its own, whose reply the session takes only as the answer that
// request expects. The session reads each context's position by the exact-key direct get, confirms
// it at the stream's leader and writes it only by a compare-and-set on the revision it holds
// (positions.UpdateNative); it writes its presence each period, dials again after a lost
// connection on its own period, moves to a new context's scope (ChangeScope), and ends the session
// by retiring every context at once (EndSession) or suspends it with every context registered.
//
// A session's own sends (Send) go into ENVOY_NOTIFICATIONS on the current context's connection
// under a publication id of 128 random bits that every retry of the send keeps (NewPublicationID),
// with package publish's answers for each acknowledgement. An agent's send is reserved with the
// catch-up service's sender budget first and settled by its answer; one whose reservation goes
// unanswered publishes nothing, and a send with no body or one past the source admission limit is
// refused before anything is sent.
//
// The package reads and writes every wire type through listenerwire and listenerwire/native and
// defines no second copy of them. Like natsdial and publish, it is a public package, so the daemon's
// module, which Go's internal rule keeps out of this module's internal packages, can import it.
package nativeclient
