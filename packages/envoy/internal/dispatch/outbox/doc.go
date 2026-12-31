// Package outbox publishes the events that Dispatch appends to NATS, one process at a time: the
// process that holds the publisher hold (Outbox).
//
// The record of the destinations that an event reached (published_destinations, recordBatch) is
// read outside this package too. GET /api/v1/agents/{session_id}/answers (sessionanswers.List)
// lists what a person wrote to a session from that record. The Claude Code plugin shows that list
// to its agents when a session starts and when a subagent starts, and the Codex plugin, built from
// the same source, shows it when a session starts. So a change to the routes that reach a session,
// or to what the record holds, changes what those agents are shown.
//
// Where Deps.RoleSender is set, each copy of an event for a role goes through Envoy's role service
// (roleForward.sendThroughRoleService), and none goes back to the forwards and keeps. Envoy keeps a
// copy for a silent holder as it does for a role that nobody holds, so only a holder that could not be
// read holds a copy back. The controller feed alone waits for a running controller.
//
// A copy that the service did not take is a wait of its own event (roleServiceWait), and never an
// error of the bus: bus.ErrUnavailable says that the bus is away, and stops the batch. A copy that is
// kept again waits for the answer of the one before it for the same role (keepAgainInTurn), so that
// the role reads its events in order.
//
// A copy that the service gave up ends before its batch is recorded (endRefusedSends): the refused
// destination and the comment about it commit together. That transaction locks the event's issue or
// document before the event's row, as a writer of an earlier event does. Where it does not commit, the
// copy is a failed send, since recordBatch writes a refusal whoever holds the publisher hold.
//
// The expiry pass starts the keeps of one role side by side, so the record of what a batch handed
// to a holder never moves back to a copy before the one it names (keptHandovers).
//
// An event counts as sent once its copy is on the kept lane. So a later event of the same issue,
// forwarded straight to the role's holder, can pass a copy that the batch left there: where the
// role's own reads failed or used up their time, until the listener's sweep hands the copy over;
// where a session claimed the role only after the batch had looked for a holder, until the drain
// that the claim starts has reached the copy. A publisher that takes over between the two events
// holds the later one back no more than the one before it.
package outbox
