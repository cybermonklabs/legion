// Package relaywire publishes what a client outside Envoy's tree needs of the listener's session
// relay (internal/bus) to read a session's frames as a session does, such as the load test's
// sessions and Dispatch's tests of a session's deliveries: the subject a session's frames come on,
// and those of a frame's headers and of a session's answers that these clients read or send. Each
// is internal/bus's own value, so internal/bus stays the one place the relay's wire is described
// and changed.
package relaywire

import "github.com/cybermonklabs/legion/packages/envoy/internal/bus"

// DeliverSubject is the subject the listener relays session sessionID's messages on.
func DeliverSubject(sessionID string) string {
	return bus.DeliverSubject(sessionID)
}

// ConnectionProbeHeader marks the listener's connection probe, which is no message of the session.
const ConnectionProbeHeader = bus.ConnectionProbeHeader

// Headers of a relayed frame; internal/bus names the others.
const (
	HeaderSubject   = bus.RelayHeaderSubject
	HeaderStreamSeq = bus.RelayHeaderStreamSeq
	HeaderStreamID  = bus.RelayHeaderStreamID
	HeaderDelivered = bus.RelayHeaderDelivered
	HeaderStoredAt  = bus.RelayHeaderStoredAt
	HeaderGap       = bus.RelayHeaderGap
)

// Words a session answers a frame with; internal/bus names the others.
const (
	ReplyReceived = bus.RelayReplyReceived
	ReplyDone     = bus.RelayReplyDone
)
