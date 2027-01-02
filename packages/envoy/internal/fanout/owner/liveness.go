package owner

import (
	"context"
	"encoding/json"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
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

type livenessValue struct {
	Process string `json:"process"`
	Leaves  bool   `json:"leaves"`
}

func encodeLiveness(process string, leaves bool) ([]byte, error) {
	if !leaves {
		return native.FanoutOwner{Process: process}.Encode()
	}
	return json.Marshal(livenessValue{Process: process, Leaves: true})
}

func leaves(value []byte) bool {
	var read livenessValue
	return json.Unmarshal(value, &read) == nil && read.Leaves
}
