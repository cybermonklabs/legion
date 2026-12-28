// Package outbox publishes the events that Dispatch appends to NATS, one process at a time: the
// process that holds the publisher hold (Outbox).
//
// The record of the destinations that an event reached (published_destinations, recordBatch) is
// read outside this package too. GET /api/v1/agents/{session_id}/answers (sessionanswers.List)
// lists what a person wrote to a session from that record. The Claude Code plugin shows that list
// to its agents when a session starts and when a subagent starts, and the Codex plugin, built from
// the same source, shows it when a session starts. So a change to the routes that reach a session,
// or to what the record holds, changes what those agents are shown.
package outbox
