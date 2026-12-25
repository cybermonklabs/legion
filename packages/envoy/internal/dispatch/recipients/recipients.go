// Package recipients holds the one copy of the SQL that reads whom an event reaches by a static
// route, and the statement that records those recipients at the event's commit.
//
// The reads (reads.go) are functions of their argument expressions, so every caller runs the same
// text over its own ids: the outbox's batch and the API pass a parameter such as $1::uuid[], and
// the write passes one id as array[$n::uuid]. Each answers the same rows, in the same order, for
// either. The outbox runs them to deliver an event (internal/dispatch/outbox), and the API runs
// them to list a thread's followers (GET /api/v1/comments/{id}/followers, internal/dispatch/api),
// so the list names what a reply reaches.
//
// It imports no package of the Dispatch server, so events, the outbox and the API can all import
// it: the model's rules come in as SQL text, and its role cap as a number (Rules), which
// events.StaticRecipientsRules holds; the role topic's prefix, a project's controller role and
// Envoy's bound on a session id it reads from contracts and listenerwire/native.
package recipients
