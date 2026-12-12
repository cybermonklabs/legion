package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire"
)

// The nonces of a partition's re-stores. A copy or marker whose store is answered as a duplicate
// of a message that is not its own is stored again under its id and a 128-bit nonce. Before that
// store, the owner creates the nonce's own key of envoy_fanout, nonce.<partition>.<copy id>
// (listenerwire.FanoutNonce): so a later store of the same copy or marker, by this owner or by one
// that recovers the partition and reads the key at its activation, goes under the same nonce, and
// the stream's duplicate window keeps it to one stored message. A session can make any number of
// such duplicates, by a role message under a raw publication id equal to envoy-fanout: and a copy
// id it computed, and each nonce has a key of its own, so no count of them stalls a partition.
//
// The create is a compare-and-set on the key holding no value, which the key's leader judges: a
// key a former owner created, for a re-store it may have landed, is taken as it stands, so a copy
// is never stored under two nonces. The owner deletes the key, in a state batch the owner key's
// revision conditions, once a checkpoint it committed reaches the key's settle_seq: the source
// whose processing owed the re-store has settled then, and no owner writes that copy or marker
// again. An owner processes its partition's sources in order and advances its checkpoint to each
// once every write of it is stored, so that source is above the checkpoint in force when the nonce
// is recorded, and the first checkpoint at or past one above it is one that settled it; settle_seq
// is the source's own sequence where the write names it, and never below one above that checkpoint.

// NonceKey is the key of envoy_fanout that holds the nonce of partition's re-store of the copy or
// marker copyID (listenerwire.FanoutNonce).
func NonceKey(partition uint32, copyID string) string {
	return noncePrefix(partition) + copyID
}

// noncePrefix is the start of each of partition's nonce keys, before the copy or marker id.
func noncePrefix(partition uint32) string { return "nonce." + partitionToken(partition) + "." }

// recordedNonce is one nonce key's value: the nonce, and the source sequence a committed checkpoint
// must reach to settle it.
type recordedNonce struct {
	nonce     string
	settleSeq uint64
}

// readNonces reads every nonce key of partition, by the copy or marker id each names: one watch of
// the bucket under the partition's prefix, which hands over each key's value up to the bucket's
// last message at its start and leaves out a deleted key, stopped once it has.
func readNonces(ctx context.Context, state jetstream.KeyValue, partition uint32) (map[string]recordedNonce, error) {
	prefix := noncePrefix(partition)
	watcher, err := state.Watch(ctx, prefix+">", jetstream.IgnoreDeletes())
	if err != nil {
		return nil, err
	}
	defer func() { _ = watcher.Stop() }()
	nonces := map[string]recordedNonce{}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case entry, open := <-watcher.Updates():
			if !open {
				return nil, errors.New("the watch of the nonce keys ended before it handed them all over")
			}
			if entry == nil {
				return nonces, nil
			}
			value, err := listenerwire.DecodeFanout[listenerwire.FanoutNonce](entry.Value())
			if err != nil {
				return nil, fmt.Errorf("nonce key %s at %d: %w", entry.Key(), entry.Revision(), err)
			}
			nonces[strings.TrimPrefix(entry.Key(), prefix)] = recordedNonce{nonce: value.Nonce, settleSeq: value.SettleSeq}
		}
	}
}

// settleFloorLocked is one above the checkpoint in force, the pending one or else the accepted one:
// the lowest settle_seq a nonce recorded now takes.
func (o *Owner) settleFloorLocked() uint64 {
	if o.pending != nil {
		return o.pending.sourceSeq + 1
	}
	return o.accepted + 1
}

// nonceFor is the nonce a key of the partition holds for id, a copy or marker, and whether one does.
func (o *Owner) nonceFor(id string) (string, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n, ok := o.nonces[id]
	return n.nonce, ok
}

// recordNonce records nonce as the nonce of a re-store of id, a copy or marker of the source at
// source (0 where it names none), by creating its key before it returns, and answers the nonce in
// force: nonce, or the one a key of id already holds, which another activation of the partition
// created. A stopped owner records nothing and answers its stop.
func (o *Owner) recordNonce(ctx context.Context, id, nonce string, source uint64) (string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.stopped != nil {
		return "", o.stopped
	}
	if n, ok := o.nonces[id]; ok {
		return n.nonce, nil
	}
	key := NonceKey(o.cfg.Partition, id)
	record := listenerwire.FanoutNonce{Nonce: nonce, SettleSeq: max(source, o.settleFloorLocked())}
	value, err := listenerwire.EncodeFanout(record)
	if err != nil {
		return "", err
	}
	_, err = o.h.state.Create(ctx, key, value)
	switch {
	case errors.Is(err, jetstream.ErrKeyExists):
		entry, err := o.h.state.Get(ctx, key)
		if err != nil {
			return "", fmt.Errorf("store: read partition %d's nonce key %s, which holds a value already: %w", o.cfg.Partition, key, err)
		}
		if record, err = listenerwire.DecodeFanout[listenerwire.FanoutNonce](entry.Value()); err != nil {
			return "", fmt.Errorf("store: partition %d's nonce key %s at %d: %w", o.cfg.Partition, key, entry.Revision(), err)
		}
	case err != nil:
		return "", fmt.Errorf("store: create partition %d's nonce key %s: %w", o.cfg.Partition, key, err)
	}
	o.nonces[id] = recordedNonce{nonce: record.Nonce, settleSeq: record.SettleSeq}
	return record.Nonce, nil
}

// deleteSettledNoncesLocked deletes each nonce key whose settle_seq the accepted checkpoint
// reaches, in state batches of at most maxBatchMessages deletes, each message conditional on the
// owner key's revision as every state batch's is, and forgets each key it deleted. A batch the
// stream does not commit stops the owner; a settled key it leaves is deleted by the first commit of
// the owner that reads it at its activation.
func (o *Owner) deleteSettledNoncesLocked(ctx context.Context) error {
	var settled []string
	for id, n := range o.nonces {
		if n.settleSeq <= o.accepted {
			settled = append(settled, id)
		}
	}
	slices.Sort(settled)
	for chunk := range slices.Chunk(settled, maxBatchMessages) {
		entries := make([]batchEntry, len(chunk))
		for i, id := range chunk {
			entries[i] = batchEntry{key: NonceKey(o.cfg.Partition, id), del: true}
		}
		if err := commitBatch(ctx, o.h.js, stateSubject(OwnerKey(o.cfg.Partition)), o.revision, entries); err != nil {
			return o.stopLocked(ErrStateWriteRefused, fmt.Errorf("delete the nonce keys the checkpoint at %d settled: %w", o.accepted, err))
		}
		for _, id := range chunk {
			delete(o.nonces, id)
		}
	}
	return nil
}
