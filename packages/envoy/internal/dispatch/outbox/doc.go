// Package outbox publishes the events that Dispatch appends to NATS, one process at a time: the
// process that holds the publisher hold (Outbox).
//
// Event delivery values live in event_delivery_state; event_delivery_queue holds outstanding
// schedules and event_delivery_publications the publication keys used by recipient catch-up.
// The views of those relations include legacy events during bounded horizon-safe seeding.
// This release mirrors changes to legacy event columns; a later gated state-only phase records
// settlement without changing a committed event row. See the store README for the release gates.
//
// The record of the destinations that an event reached (published_destinations, recordBatch) is
// read outside this package too: the store's recipients' catch-up pass (store.CatchUpRecipients)
// writes from it the rows of what an older build published. GET /api/v1/agents/{session_id}/answers
// (sessionanswers.List) lists what a person wrote to a session from two sources. One is the
// session's event_recipients rows: a write records them at its commit, and recordBatch records one
// for an event with no mark once a copy reached the session. The other is the session's mentions
// and messages: their intents while pending, and their attempts once Envoy took them. The Claude
// Code plugin shows that list to its agents when a session starts and when a subagent starts, and
// the Codex plugin, built from the same source, shows it when a session starts. So a change to the
// routes that reach a session, or to the rows recordBatch writes, changes what those agents are
// shown.
package outbox
