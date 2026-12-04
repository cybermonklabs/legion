package session

import (
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// knownJetStream is the JetStream context one attempt to open the bucket asks through: its
// requests wait knownBucketOpenWait rather than the 10 seconds nats.go gives its own by default.
// It reports grant refusals immediately on a bus client's connection, and a request while
// nats.go reconnects fails as bus.ErrReconnecting rather than a missing server version.
func knownJetStream(conn *nats.Conn) (nats.JetStreamContext, error) {
	return bus.JetStreamReadingRefusals(conn, nats.MaxWait(knownBucketOpenWait))
}
