// Package native holds the names of the native listener's stores and subjects that the NATS
// layout, its grants and the bus name before the native listener's own packages exist: the
// mailbox stream, the agent-input cut, the presence, position, transfer and context-record
// buckets, and catch-up's subject prefix. Each is written here by hand with the string the native
// listener's generated names give it, so the branch that generates them deletes this file, or the
// names it duplicates, whole. It imports nothing, so every package may take a name from it.
package native

const (
	// MailboxStream is the stream of the agents' mailboxes.
	MailboxStream = "ENVOY_MAILBOXES"

	// AgentInputCutSubject is the subject the held operator publishes an agent-input cut on.
	AgentInputCutSubject = "notifications.envoy.agentinput.cut"

	// PresenceBucket is the bucket of the sessions' presence.
	PresenceBucket = "envoy_presence"

	// PositionsBucket is the bucket of the sessions' delivery positions.
	PositionsBucket = "envoy_session_positions"

	// TransfersBucket is the bucket of the sessions' transfer states and their topic keys.
	TransfersBucket = "envoy_transfers"

	// ContextRecordsBucket is the bucket of the agents' context records.
	ContextRecordsBucket = "envoy_context_records"

	// CatchupPrefix begins every subject of catch-up's.
	CatchupPrefix = "envoy.catchup.v1."
)
