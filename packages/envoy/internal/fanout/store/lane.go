package store

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go/jetstream"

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

// withBlock is src, a source stored under a writer's lane subject (protocol.OnWriterLane), with the
// header block l reads again by its sequence (Source.HeaderBlock), which the core judges it on,
// never on nats.go's decoded Header alone. Where the stream no longer holds a message there, which
// a "no message" shows only where the source's sequence is below the stream's first one or on its
// deleted list (seqGone), src has no block, so the core copies it nowhere, as a source retention
// removed; a "no message" at any other sequence decides nothing (ErrUndecided). Any other failed or
// refused read is its error.
func (l LaneBlocks) withBlock(ctx context.Context, src protocol.Source) (protocol.Source, error) {
	block, err := l.ReadLaneBlock(ctx, src.Seq)
	if errors.Is(err, bus.ErrNoMessage) {
		var js jetstream.JetStream
		if js, err = jetstream.New(l.Client.Connection()); err == nil {
			err = seqGone(ctx, js, bus.Stream, src.Seq)
		}
		block = nil
	}
	if err != nil {
		return protocol.Source{}, err
	}
	src.HeaderBlock = block
	return src, nil
}

// DecideLaneSource is core's decision of src, a source stored under a writer's lane subject, which
// each arm's reader takes it to, as does a rebuild's arm (RebuildArm.Process): the core decides src
// with its raw header block (withBlock). A failed or refused read of the block answers its error and
// no decision: the core has not taken src, and the arm reads it again before it decides any later
// source. A moved session's backfill, whose sources the core takes in one read, gives each lane
// source its block the same way (Backfill.readSources).
func DecideLaneSource(ctx context.Context, blocks LaneBlocks, core *protocol.Partition, src protocol.Source) (protocol.Result, error) {
	src, err := blocks.withBlock(ctx, src)
	if err != nil {
		return protocol.Result{}, err
	}
	return core.Step(src)
}
