package store

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
)

// LaneBlocks reads again, from ENVOY_NOTIFICATIONS' leader on Client, the raw header block of a
// source stored under a writer's lane subject. nats.go keeps no raw block on a delivered message,
// and its decoding of one stops at the block's first empty line, past which nats-server writes a
// direct get's four headers on the answer it stores.
type LaneBlocks struct {
	Client *bus.Client
}

// ReadLaneBlock is the header block ENVOY_NOTIFICATIONS stores for its message at seq, byte for byte
// (bus.Client.StoredHeaderBlock); bus.ErrNoMessage where the stream holds no message there.
func (l LaneBlocks) ReadLaneBlock(ctx context.Context, seq uint64) ([]byte, error) {
	return l.Client.StoredHeaderBlock(ctx, bus.Stream, seq)
}

// DecideLaneSource is core's decision of src, a source stored under a writer's lane subject
// (protocol.OnWriterLane), which each arm's reader takes it to: the core decides it with the
// header block blocks reads again by its sequence (Source.HeaderBlock), never with nats.go's
// decoded Header alone. A read the stream answers with no message decides src with no block, so it
// copies nothing, as a source retention removed. Any other failed or refused read answers its error
// and no decision: the core has not taken src, and the arm reads it again before it decides any
// later source.
func DecideLaneSource(ctx context.Context, blocks LaneBlocks, core *protocol.Partition, src protocol.Source) (protocol.Result, error) {
	block, err := blocks.ReadLaneBlock(ctx, src.Seq)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		block = nil
	case err != nil:
		return protocol.Result{}, err
	}
	src.HeaderBlock = block
	return core.Step(src)
}
