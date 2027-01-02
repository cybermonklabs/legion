// Package recipients holds the one copy of the SQL that reads whom an event reaches by a static
// route, and the statement that records those recipients at the event's commit.
//
// The reads (reads.go) are functions of their argument expressions, so both callers run the same
// text over their own ids: the API passes a parameter such as $1::uuid[], and the write passes one
// id as array[$n::uuid]. Each answers the same rows, in the same order, for either. The API runs them
// to list a thread's followers (GET /api/v1/comments/{id}/followers, internal/dispatch/api), so the
// list names what a reply reaches.
//
// It imports no package of the Dispatch server, so events and the API can both import it:
// the model's rules come in as SQL text (Rules), which events.StaticRecipientsRules holds; a
// project's controller role and Envoy's bound on a session id it reads from contracts and
// listenerwire/native.
package recipients
