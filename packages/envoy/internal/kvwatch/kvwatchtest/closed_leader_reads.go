package kvwatchtest

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// ClosedLeaderReads is kv's legacy handle, whose read of the newest record of its keys from the
// stream's leader (bus.KeyValue.LastRevisionFromLeader) runs over a closed connection to the same
// server and fails with nats.ErrConnectionClosed. A watcher reads through it when the test builds the
// watcher's handle on it (bus.NewKeyValue), so a read whose stream read once its scan has ended finds
// a record past what the read applied fails (kvwatch's completeRead) and counts toward
// kvwatch.Watcher.ReadErr. The watcher's other requests keep the handle's own streams, and with them
// the waits of the client that owns the connection.
func ClosedLeaderReads(t testing.TB, kv bus.KeyValue) nats.KeyValue {
	t.Helper()
	closed := testnats.Connect(t, kv.Conn().ConnectedUrl())
	closed.Close()
	return closedLeaderReads{
		KeyValue: kv.Legacy(),
		read:     bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), closedStreams{JetStream: kv.Streams(), closed: closed}),
	}
}

type closedLeaderReads struct {
	nats.KeyValue
	read bus.KeyValue
}

func (r closedLeaderReads) LastRevisionFromLeader(ctx context.Context, keys string) (uint64, error) {
	return r.read.LastRevisionFromLeader(ctx, keys)
}

type closedStreams struct {
	jetstream.JetStream
	closed *nats.Conn
}

func (s closedStreams) Conn() *nats.Conn { return s.closed }
