// Package outbox publishes the events that Dispatch appends to NATS, one process at a time: the
// process that holds the publisher hold (Outbox).
//
// The record of the destinations that an event reached (published_destinations, recordBatch) is
// read outside this package too: the store's recipients' catch-up pass (store.CatchUpRecipients)
// writes from it the rows of what an older build published. GET /api/v1/agents/{session_id}/answers
// (sessionanswers.List) lists what a person wrote to a session from two sources. One is the
// session's event_recipients rows: recordBatch records one for an event with no mark once a copy
// reached the session, and a broker that records recipients (events.Broker.RecordRecipients) writes
// them at the commit. The other is the session's mentions and messages: their intents while
// pending, and their attempts once Envoy took them. The Claude Code plugin shows that list to its
// agents when a session starts and when a subagent starts, and the Codex plugin, built from the
// same source, shows it when a session starts. So a change to the routes that reach a session, or
// to the rows recordBatch writes, changes what those agents are shown.
//
// Where Deps.RoleSender is set, each copy of an event for a role goes through Envoy's role service
// (roleForward.sendThroughRoleService), and none goes back to the forwards and keeps. Envoy keeps a
// copy for a silent holder as it does for a role that nobody holds, so only a holder that could not be
// read holds a copy back. The controller feed alone waits for a running controller.
//
// A copy that the service delivered raises the epoch of its role in the transaction of its record
// (raiseEpochs). Where a later holder of the role has already acted, the event has still reached the
// role, and the graph is not told that the former holder holds it.
//
// A copy that the service did not take is a wait of its own event (roleServiceWait), and never an
// error of the bus: bus.ErrUnavailable says that the bus is away, and stops the batch. A copy that is
// kept again waits for the answer of the one before it for the same role (keepAgainInTurn), so that
// the role reads its events in order.
//
// The service repeats a refusal for 72 hours to every send under the same id. So a copy that may go again
// after one takes the next number of its event and role before it goes out (takeNewID), at most once a
// minute, and a copy that is kept again takes the number after the newest (expiryClaimQuery).
//
// A copy that the service gave up ends before its batch is recorded (endUntakenSends): the refused
// destination and the comment about it commit together. That transaction locks the event's issue or
// document before the event's row, as a writer of an earlier event does. Where it does not commit, the
// copy is a failed send, since recordBatch writes a refusal whoever holds the publisher hold.
package outbox
