package kvwatchtest

import (
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
)

// ClosedLeaderReads is streams, a bucket's jetstream context, whose connection is a closed one to
// the same server: a watcher's read of the newest record of its keys from the stream's leader
// (bus.KeyValue.LastRevisionFromLeader) sends on that connection and fails with
// nats.ErrConnectionClosed, while its stream reads and watches go through streams. A watcher reads
// through it when the test builds the watcher's handle on it (bus.NewKeyValue), so a read whose
// stream read once its scan has ended finds a record past what the read applied fails (kvwatch's
// completeRead) and counts toward kvwatch.Watcher.ReadErr.
func ClosedLeaderReads(t testing.TB, streams jetstream.JetStream) jetstream.JetStream {
	t.Helper()
	closed := testnats.Connect(t, streams.Conn().ConnectedUrl())
	closed.Close()
	return closedLeaderReads{JetStream: streams, closed: closed}
}

type closedLeaderReads struct {
	jetstream.JetStream
	closed *nats.Conn
}

func (s closedLeaderReads) Conn() *nats.Conn { return s.closed }
