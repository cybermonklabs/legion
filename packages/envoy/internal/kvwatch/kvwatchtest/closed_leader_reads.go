package kvwatchtest

import (
	"context"

	"github.com/nats-io/nats.go"
)

// ClosedLeaderReads is kv, a bucket's legacy handle, whose read of the newest record of its keys from
// the stream's leader (bus.KeyValue.LastRevisionFromLeader) fails with nats.ErrConnectionClosed. A
// watcher reads through it when the test builds the watcher's handle on it (bus.NewKeyValue), so a
// read whose stream read once its scan has ended finds a record past what the read applied fails
// (kvwatch's completeRead) and counts toward kvwatch.Watcher.ReadErr. The watcher's other requests
// keep the handle's own streams, and with them the waits of the client that owns the connection.
func ClosedLeaderReads(kv nats.KeyValue) nats.KeyValue { return closedLeaderReads{kv} }

type closedLeaderReads struct{ nats.KeyValue }

func (closedLeaderReads) LastRevisionFromLeader(context.Context, string) (uint64, error) {
	return 0, nats.ErrConnectionClosed
}
