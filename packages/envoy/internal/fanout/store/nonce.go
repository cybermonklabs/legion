package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/listenerwire"
)

// The nonces of a partition's checkpoint. A copy or marker whose store is answered as a duplicate
// of a message that is not its own is stored again under its id and a 128-bit nonce, and the owner
// records that nonce in its checkpoint, in a state batch it commits, before that publish: so a
// later store of the same copy or marker, by this owner or by one that recovers the checkpoint,
// goes under the same nonce, and the stream's duplicate window keeps it to one stored message.
//
// A nonce stays recorded until a committed checkpoint passes the source whose processing owed the
// re-store, since only then does no owner write that copy or marker again. The owner processes
// sources in order and advances its checkpoint only to a source every write of which is stored,
// so that source is above the checkpoint in force when the nonce is recorded, and the first
// checkpoint at or past one above it is one that has settled that source: a nonce clears at the
// first committed checkpoint that reaches one above the checkpoint it was recorded under. A
// backfilled copy, of a source older than the registration that owes it, clears so too.
//
// The checkpoint holds at most listenerwire.FanoutCheckpointNoncesMax nonces: at that count the
// owner takes no further source until a committed checkpoint clears one (AwaitNonceRoom), and it
// drops none.

// ErrNonceBound is wrapped by the error of a copy or marker whose re-store needs a nonce while the
// checkpoint holds listenerwire.FanoutCheckpointNoncesMax nonces that no committed checkpoint
// clears yet. Nothing is stored or dropped: the copy or marker waits, unsettled, like a copy
// refused for a passing cause.
var ErrNonceBound = errors.New("store: the checkpoint holds as many nonces as it takes")

// recordedNonce is one nonce the checkpoint records: the nonce, the source sequence a committed
// checkpoint must reach to clear it, and the fields of its record this release does not know. A
// nonce a recovered checkpoint carried has clearAt 0 until the owner stores its copy or marker
// again, which sets it as a new recording does.
type recordedNonce struct {
	nonce   string
	clearAt uint64
	unknown listenerwire.FanoutUnknown
}

// recoveredNonces is nonces with each of carried, a recovered checkpoint's nonces, that it does
// not hold, each with no clearAt yet.
func recoveredNonces(nonces map[string]recordedNonce, carried []listenerwire.FanoutNonce) map[string]recordedNonce {
	if len(carried) == 0 {
		return nonces
	}
	out := maps.Clone(nonces)
	for _, n := range carried {
		if _, ok := out[n.CopyID]; !ok {
			out[n.CopyID] = recordedNonce{nonce: n.Nonce, unknown: n.Unknown}
		}
	}
	return out
}

// checkpointWith is checkpoint encoded as a state batch writes it, with the nonces of nonces that
// it does not clear, each id once and in ascending order, and those nonces.
func checkpointWith(checkpoint listenerwire.FanoutCheckpoint, nonces map[string]recordedNonce) ([]byte, map[string]recordedNonce, error) {
	remaining := make(map[string]recordedNonce, len(nonces))
	checkpoint.Nonces = make([]listenerwire.FanoutNonce, 0, len(nonces))
	for _, id := range slices.Sorted(maps.Keys(nonces)) {
		n := nonces[id]
		if n.clearAt != 0 && checkpoint.SourceSeq >= n.clearAt {
			continue
		}
		remaining[id] = n
		checkpoint.Nonces = append(checkpoint.Nonces, listenerwire.FanoutNonce{CopyID: id, Nonce: n.nonce, Unknown: n.unknown})
	}
	encoded, err := listenerwire.EncodeFanout(checkpoint)
	if err != nil {
		return nil, nil, err
	}
	return encoded, remaining, nil
}

// clearNoncesLocked takes remaining, the nonces a committed checkpoint carried, as the owner's, and
// wakes each wait for room among them where that cleared one.
func (o *Owner) clearNoncesLocked(remaining map[string]recordedNonce) {
	cleared := len(remaining) < len(o.nonces)
	o.nonces = remaining
	if cleared {
		close(o.nonceCleared)
		o.nonceCleared = make(chan struct{})
	}
}

// clearAtLocked is the source sequence a committed checkpoint must reach to clear a nonce recorded
// now: one above the checkpoint in force, the pending one or else the accepted one.
func (o *Owner) clearAtLocked() uint64 {
	if o.pending != nil {
		return o.pending.checkpoint.SourceSeq + 1
	}
	return o.accepted + 1
}

// nonceFor is the nonce the checkpoint records for id, a copy or marker, and whether it records
// one. A nonce a recovered checkpoint carried is taken as recorded now, so the checkpoint that
// settles the source being processed clears it.
func (o *Owner) nonceFor(id string) (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n, ok := o.nonces[id]
	if ok && n.clearAt == 0 {
		n.clearAt = o.clearAtLocked()
		o.nonces[id] = n
	}
	return n.nonce, ok
}

// recordNonce records nonce for id, a copy or marker, and commits a state batch that carries it
// before it returns: the pending progress, or the accepted checkpoint again where none is pending.
// An owner that has advanced to no checkpoint records nothing. With the checkpoint at
// listenerwire.FanoutCheckpointNoncesMax nonces, it commits the pending progress first, which
// clears each nonce that progress settles, and refuses with ErrNonceBound where none clears; it
// drops no nonce. A batch the stream does not commit stops the owner.
func (o *Owner) recordNonce(ctx context.Context, id, nonce string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.stopped != nil {
		return o.stopped
	}
	if _, ok := o.nonces[id]; ok {
		return fmt.Errorf("store: partition %d's checkpoint records a nonce for %s already", o.cfg.Partition, id)
	}
	if len(o.nonces) >= listenerwire.FanoutCheckpointNoncesMax {
		if err := o.commitLocked(ctx); err != nil {
			return err
		}
		if len(o.nonces) >= listenerwire.FanoutCheckpointNoncesMax {
			return fmt.Errorf("store: partition %d's re-store of %s: %w", o.cfg.Partition, id, ErrNonceBound)
		}
	}
	if o.pending == nil {
		if o.checkpoint == nil {
			return fmt.Errorf("store: partition %d's owner records a nonce for %s before it advanced to a checkpoint", o.cfg.Partition, id)
		}
		o.pending = &progress{checkpoint: *o.checkpoint, state: map[string][]byte{}}
	}
	o.nonces[id] = recordedNonce{nonce: nonce, clearAt: o.clearAtLocked()}
	return o.commitLocked(ctx)
}

// AwaitNonceRoom returns once the checkpoint has room for another nonce, at once while it has. The
// owner's arm calls it before it takes its next source: at listenerwire.FanoutCheckpointNoncesMax
// nonces it takes no further source until a committed checkpoint clears one, and it drops neither
// a nonce nor a source meanwhile. Each call that waits counts once in NonceWaits. It answers ctx's
// error when ctx ends first, and the owner's stop when it stops.
func (o *Owner) AwaitNonceRoom(ctx context.Context) error {
	o.mu.Lock()
	counted := false
	for {
		if o.stopped != nil {
			o.mu.Unlock()
			return o.stopped
		}
		if len(o.nonces) < listenerwire.FanoutCheckpointNoncesMax {
			o.mu.Unlock()
			return nil
		}
		if !counted {
			o.nonceWaits++
			counted = true
		}
		cleared := o.nonceCleared
		o.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-o.ctx.Done():
			return o.Err()
		case <-cleared:
		}
		o.mu.Lock()
	}
}

// NonceWaits is how many times the owner waited for room among the checkpoint's nonces before it
// took a source (AwaitNonceRoom).
func (o *Owner) NonceWaits() uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.nonceWaits
}
