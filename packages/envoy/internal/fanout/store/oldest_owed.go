package store

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// SeqState is what a read of one sequence of ENVOY_NOTIFICATIONS found (OldestOwedSeq).
type SeqState int

const (
	// SeqHolds is a sequence that holds a message.
	SeqHolds SeqState = iota
	// SeqGone is a sequence proven gone: the read found a message above it.
	SeqGone
	// SeqUndecided is a sequence the read decided neither way: a load error, or a deposed
	// leader's short answer.
	SeqUndecided
)

// OldestOwedSeq is the sequence of ENVOY_NOTIFICATIONS whose stored time a partition's lag is
// measured from, its oldest owed source, decided from checkpoint, the partition's committed
// checkpoint, stream, ENVOY_NOTIFICATIONS' STREAM.INFO answer at its leader, and lookup, a read of
// one sequence of it. It answers the sequence and true, false where nothing is owed, and an error
// wrapping ErrUndecided where the answers decide nothing, which the caller counts as a failed read.
//
// The answer is undecided, before any other case, where the checkpoint is of the stream's identity
// and the stream's last sequence is below it, the stale answer of a deposed leader; and where the
// stream is empty, its first sequence above its last or its last 0, while the checkpoint names a
// held pair. Nothing is owed only where the checkpoint names no held pair and the stream is empty
// or holds nothing past a checkpoint of its identity. Otherwise the candidates are the held source,
// where the checkpoint names one, and the first source above the committed checkpoint: the stream's
// first sequence where the checkpoint is of another identity, and the sequence after the checkpoint
// where it is below the stream's last. A candidate below the stream's first sequence, of another
// identity or proven gone gives way to the stream's first sequence, since retention has passed it
// or the position it is counted from names no source of this stream; a candidate the lookup decides
// nothing about makes the answer undecided. The oldest candidate is the answer.
func OldestOwedSeq(checkpoint listenerwire.FanoutCheckpoint, stream bus.StreamStatus, lookup func(seq uint64) SeqState) (uint64, bool, error) {
	ownIdentity := checkpoint.SourceStreamID == stream.ID
	if ownIdentity && stream.LastSequence < checkpoint.SourceSeq {
		return 0, false, fmt.Errorf("%w: ENVOY_NOTIFICATIONS %s answers its last sequence %d, below the committed checkpoint %d", ErrUndecided, stream.ID, stream.LastSequence, checkpoint.SourceSeq)
	}
	empty := stream.LastSequence == 0 || stream.FirstSequence > stream.LastSequence
	held := checkpoint.LowestHeldSeq != nil
	if empty && held {
		return 0, false, fmt.Errorf("%w: ENVOY_NOTIFICATIONS %s answers empty while the checkpoint holds source %d of %s", ErrUndecided, stream.ID, *checkpoint.LowestHeldSeq, checkpoint.LowestHeldStreamID)
	}
	if !held && (empty || ownIdentity && checkpoint.SourceSeq >= stream.LastSequence) {
		return 0, false, nil
	}
	type candidate struct {
		streamID string
		seq      uint64
	}
	var candidates []candidate
	if held {
		candidates = append(candidates, candidate{checkpoint.LowestHeldStreamID, *checkpoint.LowestHeldSeq})
	}
	switch {
	case !ownIdentity:
		candidates = append(candidates, candidate{stream.ID, stream.FirstSequence})
	case checkpoint.SourceSeq < stream.LastSequence:
		candidates = append(candidates, candidate{stream.ID, checkpoint.SourceSeq + 1})
	}
	var oldest uint64
	for i, c := range candidates {
		seq := c.seq
		if c.streamID != stream.ID || seq <= stream.FirstSequence {
			seq = stream.FirstSequence
		} else {
			switch lookup(seq) {
			case SeqGone:
				seq = stream.FirstSequence
			case SeqUndecided:
				return 0, false, fmt.Errorf("%w: the read of ENVOY_NOTIFICATIONS %s at %d decided nothing", ErrUndecided, stream.ID, seq)
			}
		}
		if i == 0 || seq < oldest {
			oldest = seq
		}
	}
	return oldest, true, nil
}
