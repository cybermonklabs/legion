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
// Arms (arms.go) is the SQL form of each static route that the outbox's lookup path applies in Go
// (selectEventDestinations), and Statement (statement.go) joins the arms an event admits into the
// one statement that events.Broker queues right after the event's insert. So two rules exist
// twice: takesClaimantRoute and takesPrimaryAuthors are Go in the outbox, for an event with no
// mark, and SQL here, for the write; the Go forms serve the lookup path alone and go with it. The
// outbox's TestEveryEventThatHadARecipientLookupWritesItsRecipientsAtCommit holds the two forms
// together, and events' TestTheRoutePatternsReadARouteAsParseRouteDoes holds the two readers of
// the route patterns, model.ParseRoute and the arms' substring(route from <pattern>), together.
//
// It imports no package of the server, so events, the outbox and the API can all import it: the
// model's rules come in as SQL text (Rules).
package recipients
