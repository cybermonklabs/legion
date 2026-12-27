package jsstore

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
)

// MaxMessageBytes returns the lower of two stated limits on the header and body bytes of one
// message together: the stream's max_msg_size, read once at its leader, and the payload limit in
// the last INFO that the captured connection received. A stream limit of -1 restricts nothing, so
// the server's limit stands alone; a stream limit of 0 is returned as 0. A limit that either side
// omits or states invalidly, another stream identity and an ended attempt are each an error,
// never a larger limit.
//
// The leader of a replicated stream also counts the Nats-Request-Info header that an account's
// service import adds, so it can refuse a message within that many bytes of max_msg_size.
func (m *Mailbox) MaxMessageBytes(ctx context.Context) (int64, error) {
	ctx, done, err := m.connection.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer done()
	page, err := m.connection.info(ctx, m.stream, "", 0)
	if err != nil {
		return 0, err
	}
	server := m.connection.conn.MaxPayload()
	if err := m.connection.attempt.Err(); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if id := page.Config.Metadata[bus.StreamIDMetadataKey]; id != m.streamID {
		return 0, fmt.Errorf("jsstore: stream %s identity changed from %s to %q during this attempt", m.stream, m.streamID, id)
	}
	if server <= 0 {
		return 0, fmt.Errorf("jsstore: the connection's server states no positive payload limit: %d", server)
	}
	if page.Config.MaxMsgSize == nil {
		return 0, fmt.Errorf("jsstore: stream %s info omits its message size limit", m.stream)
	}
	limit := *page.Config.MaxMsgSize
	if limit < -1 {
		return 0, fmt.Errorf("jsstore: stream %s states an invalid message size limit: %d", m.stream, limit)
	}
	if limit == -1 {
		return server, nil
	}
	return min(limit, server), nil
}
