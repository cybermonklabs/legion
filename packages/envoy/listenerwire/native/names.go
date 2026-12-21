// Package native holds the names of the native listener's stores and subjects that the NATS
// layout, its grants and the bus name: the mailbox stream and its session, role and fence
// families, the agent-input cut, the retirement records, the presence, position, transfer and
// context-record buckets, and catch-up's subject prefix. Each is written here by hand with the
// string the native listener's generated names give it. It imports nothing, so every package may
// take a name from it.
package native

const (
	// MailboxStream is the stream of the agents' mailboxes.
	MailboxStream = "ENVOY_MAILBOXES"

	// SessionMailboxPrefix begins each session's mailbox, which fan-out writes.
	SessionMailboxPrefix = "notifications.envoy.mailbox.session."

	// RoleMailboxPrefix begins each role's mailbox, which the role service's storage identity
	// writes.
	RoleMailboxPrefix = "notifications.envoy.mailbox.role."

	// MailboxFencePrefix begins each mailbox partition's fence, which fan-out writes.
	MailboxFencePrefix = "notifications.envoy.mailbox.fence."

	// AgentInputCutSubject is the subject the held operator publishes an agent-input cut on.
	AgentInputCutSubject = "notifications.envoy.agentinput.cut"

	// RetirePrefix begins each retirement record, which fan-out writes.
	RetirePrefix = "notifications.envoy.retire."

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
