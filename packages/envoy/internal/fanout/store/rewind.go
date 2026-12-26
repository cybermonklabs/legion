package store

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/listenerwire"
)

// HoldsOwnerKey is the owner key rule of an owner that reads a writer hold outside a copy
// writer's recovery, as the router does: it reads the owner key at envoy_fanout's leader and stops
// the owner (ErrRestored) unless its last write is still the owner's, at the owner's revision.
func (o *Owner) HoldsOwnerKey(ctx context.Context) error { return o.checkOwnerKey(ctx) }

// Rewind takes the owner's committed checkpoint back to checkpoint, the one a restore of
// envoy_fanout put back on the slot's checkpoint key, below the last its batches committed and
// under the same identity of ENVOY_NOTIFICATIONS, and drops the progress no batch has committed:
// the sources after checkpoint are processed again, so each later checkpoint starts from it and
// carries the fields of checkpoint this release does not know. The owner key is not read here: a
// restore that took it back fails the next batch's compare-and-set. It waits for a commit under
// way, so no batch the owner sent before lands after it.
func (o *Owner) Rewind(checkpoint listenerwire.FanoutCheckpoint) error {
	o.writes.Lock()
	defer o.writes.Unlock()
	o.mu.Lock()
	defer o.mu.Unlock()
	if stop := o.stopped.Load(); stop != nil {
		return stop
	}
	if checkpoint.SourceStreamID != o.acceptedStream || checkpoint.SourceSeq > o.accepted {
		return fmt.Errorf("store: partition %d's checkpoint at %d of %s is no restored one below its committed %d of %s",
			o.cfg.Partition, checkpoint.SourceSeq, checkpoint.SourceStreamID, o.accepted, o.acceptedStream)
	}
	encoded, err := listenerwire.EncodeFanout(checkpoint)
	if err != nil {
		return err
	}
	o.committedCheckpoint = encoded
	o.accepted, o.pending, o.unknown = checkpoint.SourceSeq, nil, checkpoint.Unknown
	clear(o.recipientProgress)
	clear(o.committedRecipients)
	o.noncePurgeRead = false
	return nil
}
