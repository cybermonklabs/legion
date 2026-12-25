package listenerwire

// RoleLaneException is the one body of a report that a message was not delivered: the payload of
// the exception envelope the listener publishes on notifications.envoy.exceptions.<the original
// topic> for a role lane's forward or a followed topic's fan-out it could not complete
// (cmd/listener's deliveryExceptionEnvelope), and the body of a stored notice to a project's
// daemon (bus.KeptDaemonNotice, an alias of this type). The Legion daemon reads both
// (packages/daemon/internal/daemon, notice_exceptions.go). The writers and the readers share this
// declaration, so a tag that drifts on one side cannot decode as a zero value on the other.
//
// It names the original message - its topic, event id, summary, payload, dedupe key, source and
// source session - the session the forward went to, and why the message was not delivered. A
// reader decides what the report does by Reason alone.
type RoleLaneException struct {
	OriginalTopic string `json:"original_topic"`
	EventID       string `json:"event_id"`
	// Reason is why the message was not delivered: one of the listener's reasons
	// (delivery_failed, no_holder, unclaimed, holder_lapsed), or a stored notice's final reason
	// (expired, lost, recipient_refused). It is an open string.
	Reason string `json:"reason"`
	// ReadState is what the writer knows of whether the original message was read before the
	// writer gave up on it: "unknown" where it cannot tell, as for a message it imported or
	// recovered, and any other string a later writer adds. It is an open string beside Reason and
	// never inside Payload: an absent field is the native path, and a present value, the empty
	// string included, is kept verbatim apart from absence. A present value never shows that
	// nobody read the message, and it decides no outcome. The listener writes none.
	ReadState        *string `json:"read_state,omitempty"`
	RecipientSession string  `json:"recipient_session,omitempty"`
	PayloadSummary   string  `json:"payload_summary"`
	// Payload is the original message's payload whole, as its sender wrote it: for a notice of the
	// daemon's outbox, that notice's own JSON, which the daemon decodes strictly. No field of
	// this report goes inside it. The report of a publish the listener refused leaves out a payload
	// past 64 KiB (cmd/listener's refusalExceptionBound) and keeps PayloadSummary.
	Payload string `json:"payload"`
	// DedupeKey is the original message's own dedupe key. A stored notice's own id is its
	// Nats-Msg-Id header, never this field.
	DedupeKey     string `json:"dedupe_key"`
	Source        string `json:"source"`
	SourceSession string `json:"source_session"`
}
