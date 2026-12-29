package session

import (
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func knownJetStream(conn *nats.Conn, wait time.Duration) (nats.JetStreamContext, error) {
	return bus.JetStreamReadingRefusals(conn, nats.MaxWait(wait))
}
