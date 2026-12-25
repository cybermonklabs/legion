package listenerclient

import (
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// The headers of a relay frame, as the listener's session relay writes them
// (packages/envoy/cmd/listener/session_relay.go).
const (
	// HeaderSubject is the subject the stream stored the message on.
	HeaderSubject = "Envoy-Subject"
	// HeaderStreamSeq is the message's stream sequence, in decimal.
	HeaderStreamSeq = "Envoy-Stream-Seq"
	// HeaderStreamID is the stream's identity (bus.StreamIDMetadataKey).
	HeaderStreamID = "Envoy-Stream-Id"
	// HeaderDelivered is how many times the consumer has delivered the message, 1 the first.
	HeaderDelivered = "Envoy-Delivered"
	// HeaderStoredAt is when the stream stored the message, RFC 3339 with nanoseconds, UTC.
	HeaderStoredAt = "Envoy-Stored-At"
	// HeaderGap is "true" on the first frame after messages the session had not taken are gone.
	HeaderGap = "Envoy-Gap"
)

// RelayFrame is one relay frame as a session reads it (ReadRelayFrame). A header the frame lacks,
// or carries in a form it cannot be read in, leaves its field at the zero value.
type RelayFrame struct {
	Subject   string
	StreamSeq uint64
	StreamID  string
	Delivered int
	StoredAt  time.Time
	Gap       bool
	Reply     string
	Data      []byte
}

// ReadRelayFrame reads m, a message on a session's relay subject that is no connection probe
// (IsConnectionProbe), as a relay frame.
func ReadRelayFrame(m *nats.Msg) RelayFrame {
	frame := RelayFrame{
		Subject:  m.Header.Get(HeaderSubject),
		StreamID: m.Header.Get(HeaderStreamID),
		Gap:      m.Header.Get(HeaderGap) == "true",
		Reply:    m.Reply,
		Data:     m.Data,
	}
	frame.StreamSeq, _ = strconv.ParseUint(m.Header.Get(HeaderStreamSeq), 10, 64)
	frame.Delivered, _ = strconv.Atoi(m.Header.Get(HeaderDelivered))
	if storedAt, err := time.Parse(time.RFC3339Nano, m.Header.Get(HeaderStoredAt)); err == nil {
		frame.StoredAt = storedAt
	}
	return frame
}

// IsConnectionProbe reports whether m is the listener's connection probe of the relay subject
// (bus.ConnectionProbeHeader) rather than a relay frame. A session answers a probe
// bus.RelayReplyDone when it carries a reply subject, before it reads anything else of it, and
// takes nothing from it: no frame, no envelope, no count.
func IsConnectionProbe(m *nats.Msg) bool {
	return m.Header.Get(bus.ConnectionProbeHeader) == "1"
}

var replyBodies = map[string][]byte{
	bus.RelayReplyReceived: []byte(bus.RelayReplyReceived),
	bus.RelayReplyProgress: []byte(bus.RelayReplyProgress),
	bus.RelayReplyDone:     []byte(bus.RelayReplyDone),
	bus.RelayReplyNak:      []byte(bus.RelayReplyNak),
}

// Reply answers m, a relay frame or a connection probe, with word on its reply subject. It refuses
// a word that is none of the four replies (bus.RelayReplyReceived, bus.RelayReplyProgress,
// bus.RelayReplyDone, bus.RelayReplyNak), since the listener's relay socket passes on no other
// body, and a message that carries no reply subject, and sends nothing for either.
func Reply(m *nats.Msg, word string) error {
	body, ok := replyBodies[word]
	if !ok {
		return fmt.Errorf("%q is no reply to a relay frame: a session answers %s, %s, %s or %s",
			word, bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak)
	}
	if m.Reply == "" {
		return fmt.Errorf("answer %s to the message on %s: %w", word, m.Subject, nats.ErrMsgNoReply)
	}
	return m.Respond(body)
}
