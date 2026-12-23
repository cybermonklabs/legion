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
// Arms (arms.go) is the write's form of each static route that the outbox's lookup path applies
// (selectEventDestinations), and Statement (statement.go) joins the arms an event admits into the
// one statement that events.Broker queues right after the event's insert. The lookup path routes
// only an event with no mark, and its Go goes with it; until then the route table has two forms.
// Both call one copy of: which events reach an issue's claimant (TellsClaimant) and its spec's
// credits (TellsSpecCredits), the comment thread an event is in (EventThread), the claim
// (IssueSessionClaimantSQL) and the reads. Every other rule of the table exists twice. The rest of
// each route's gate on the event's type and payload is Go in both: the targeted message, the types
// and payload fields each route takes, and the commented document. The rules over what the write
// reads at the commit are Go in the outbox and SQL here: the parse of a route and of an answer's
// party (model.ParseRoute), whether a session claims the issue, whether the issue's routing lets
// its spec's credits hear a comment (ReachesSpecCredits), the leave rule (threadLeave.keeps), the
// mention rule (mentionDecidesCopy) and the skip of the actor (recipientFilter), which is Go here
// too for a session the payload names (isActor). The outbox's
// TestEveryEventThatHadARecipientLookupWritesItsRecipientsAtCommit holds the two forms together,
// and events' TestTheRoutePatternsReadARouteAsParseRouteDoes holds the two readers of the route
// patterns, model.ParseRoute and the arms' substring(route from <pattern>), together.
//
// It imports no package of the server, so events, the outbox and the API can all import it: the
// model's rules come in as SQL text, and its address bound as a number (Rules).
package recipients
