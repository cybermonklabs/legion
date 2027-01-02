// Package outbox publishes the events that Dispatch appends to NATS, one process at a time: the
// process that holds the publisher hold (Outbox).
//
// Event delivery values live in event_delivery_state; event_delivery_queue holds outstanding
// schedules and event_delivery_publications the publication keys used by recipient catch-up.
// Triggers on the state keep the other two. A record changes no committed event row: events still has
// delivery columns of its own, which nothing here reads or writes. See the store README for the
// release gates.
//
// The record of the destinations that an event reached (published_destinations) is written by
// recordBatch, and by nameSessions for a session's copy whose answer came too late for it. It is
// read outside this package too: the store's recipients' catch-up pass (store.CatchUpRecipients)
// writes from it the rows of what an older build published. GET /api/v1/agents/{session_id}/answers
// (sessionanswers.List) lists what a person wrote to a session from two sources. One is the
// session's event_recipients rows: recordBatch, or lateCopies once the event is published, records
// one for an event with no mark once a copy reached the session, and a broker that records
// recipients (events.Broker.RecordRecipients) writes them at the commit. The other is the session's mentions and messages: their intents while
// pending, and their attempts once Envoy took them. A reader with commandOutcomes also gets each
// command that the session accepted and that failed with a recorded outcome or the exact stopped
// receipt; any other reader gets such a command only where another source lists it. The Claude Code
// plugin shows that list to its agents when a session starts and when a subagent starts, and the
// Codex plugin, built from the same source, shows it when a session starts. So a change to the
// routes that reach a session, or to the rows recordBatch writes, changes what those agents are
// shown.
//
// Each copy of an event for a role goes through Envoy's role service (roleForward.send). Envoy keeps a
// copy for a silent holder as it does for a role that nobody holds, so only a holder that could not be
// read holds a copy back. The controller feed alone waits for a running controller.
//
// A copy that the service delivered raises the epoch of its role in the transaction of its record
// (raiseEpochs). Where a later holder of the role has already acted, the event has still reached the
// role, and the graph is not told that the former holder holds it.
//
// A copy that the service did not take is a wait of its own event (roleServiceWait), and never an
// error of the bus: bus.ErrUnavailable says that the bus is away, and stops the batch.
//
// The service repeats a refusal for 72 hours to every send under the same id. So a copy that may go again
// after one takes the next number of its event and role before it goes out (takeNewID), at most once a
// minute.
//
// A copy that the service gave up ends before its batch is recorded (endUntakenSends): the refused
// destination and the comment about it commit together. That transaction locks the event's issue or
// document before the event's row, as a writer of an earlier event does. Where it does not commit, the
// copy is a failed send, since recordBatch writes a refusal whoever holds the publisher hold.
//
// A record leaves an event open where the batch read no recipients' mark (event_recipients_written)
// and one stands by now, since the batch did not know the settled recipients. So whatever settles an
// event's recipients must lock its events' rows for no key update, in the order of their ids, before
// it writes a mark, and must read in a later statement of that transaction that the event is still
// unpublished in event_delivery. A record locks the same rows first and in the same order, then their
// delivery state, and reads the marks in a later statement: a statement that waits for a row lock
// still reads every other table as it stood when the statement began.
//
// Before its first send, a batch writes for each role that it is about to try when that try begins
// (openRoleTries), and its record closes those tries. So the limit of a role's copy counts from before
// its first send, and a process that stops before its record leaves an open try, which every later end
// tells as a doubt.
//
// An event counts as sent once its copy is on the kept lane. So a later event of the same issue,
// forwarded straight to the role's holder, can pass a copy that the batch left there: where the
// role's own reads failed or used up their time, until the listener's sweep hands the copy over;
// where a session claimed the role only after the batch had looked for a holder, until the drain
// that the claim starts has reached the copy. A publisher that takes over between the two events
// holds the later one back no more than the one before it.
//
// A copy that leaves its kept lane at the end of its hour is told by an expiry notice
// (bus.KeptExpiredSubjectPrefix). The expiry pass ends the copy on it and queues the comment that tells
// its author, and it never keeps a copy again.
package outbox
