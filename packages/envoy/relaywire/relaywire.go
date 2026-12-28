// Package relaywire publishes the wire of the listener's session relay (internal/bus) for a client
// outside Envoy's tree that reads a session's frames as a session does, such as the load test's
// sessions and Dispatch's tests of a session's deliveries: the subject a session's frames come on,
// the headers a frame carries and the words a session answers it with. Each is internal/bus's own
// value, so internal/bus stays the one place the relay's wire is described and changed.
package relaywire

import "github.com/sjawhar/envoy/internal/bus"

// DeliverSubject is the subject the listener relays session sessionID's messages on.
func DeliverSubject(sessionID string) string {
	return bus.DeliverSubject(sessionID)
}

// ConnectionProbeHeader marks the listener's connection probe, which is no message of the session.
const ConnectionProbeHeader = bus.ConnectionProbeHeader

// The headers of a relayed frame.
const (
	HeaderSubject   = bus.RelayHeaderSubject
	HeaderStreamSeq = bus.RelayHeaderStreamSeq
	HeaderStreamID  = bus.RelayHeaderStreamID
	HeaderDelivered = bus.RelayHeaderDelivered
	HeaderStoredAt  = bus.RelayHeaderStoredAt
	HeaderGap       = bus.RelayHeaderGap
)

// The words a session answers a frame with.
const (
	ReplyReceived = bus.RelayReplyReceived
	ReplyDone     = bus.RelayReplyDone
)
