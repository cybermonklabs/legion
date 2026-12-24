// Package outbox publishes the events that Dispatch appends to NATS, one process at a time: the
// process that holds the publisher hold (Outbox).
//
// The record of the destinations that an event reached (published_destinations, recordBatch) is
// read outside this package too: the store's recipients' catch-up pass (store.CatchUpRecipients)
// writes from it the rows of what an older build published. GET /api/v1/agents/{session_id}/answers
// (sessionanswers.List) lists what a person wrote to a session from that session's
// event_recipients rows, which a write records at its commit and recordBatch records for an event
// with no mark, a row for each of its destinations once the event reached it, and from its pending
// mention and message intents. Claude Code's plugin shows that
// list to its agents when a session starts and when a subagent starts. So a change to the routes
// that reach a session, or to the rows recordBatch writes, changes what those agents are shown.
package outbox
