package owner

import (
	"context"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
)

// Liveness reads and writes the liveness keys; bus.KeyValue has these methods. A process outlives its
// connections, so a caller that replaces them gives one that goes on with the present one.
type Liveness interface {
	Bucket() string
	ReadStreamState(ctx context.Context) (bus.StreamState, error)
	StoredKeys(ctx context.Context, keys string, through uint64) ([]string, error)
	ReadFromLeader(ctx context.Context, key string) (bus.LeaderEntry, error)
	PutWithin(ctx context.Context, key string, value []byte) (uint64, error)
	DeleteWithin(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error
}
