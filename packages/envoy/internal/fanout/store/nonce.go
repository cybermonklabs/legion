package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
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
// is never stored under two nonces. The owner purges the key, in a state batch the owner key's
// revision conditions, once a checkpoint it committed reaches the key's settle_seq: the source
// whose processing owed the re-store has settled then, and no owner writes that copy or marker
// again. An owner processes its partition's sources in order and advances its checkpoint to each
// once every write of it is stored, so that source is above the checkpoint in force when the nonce
// is recorded, and the first checkpoint at or past one above it is one that settled it; settle_seq
// is the source's own sequence where the write names it, and never below one above that checkpoint.
//
// The purge marker carries Nats-TTL nonceMarkerTTL, so envoy_fanout, which has no age limit, keeps
// nothing of a settled key: the marker rolls up the key's subject, so each replica drops the key's
// value as it applies the marker, in the stream's order, and the marker then leaves on its own.
// Every read of a nonce key is a read at the stream's leader (readNonces, recordNonce), where a
// subject that holds nothing and one that holds the marker both read as a key with no value.

// nonceMarkerTTL is the Nats-TTL of the purge marker of a settled nonce key: one second, the shortest
// a stream takes (nats-server v2.15.1 refuses a shorter one, server/stream.go parseMessageTTL, and
// reads a TTL of 0 as none). No read needs the marker to stay longer. A reader at the leader reads a
// key with no value whether the marker is there or gone; a replica that lags behind the leader holds
// the key's value until it applies the marker, whatever its TTL, and never again after, since it
// expires the marker only once it stores it; and a read that walks the keys one message at a time
// skips a marker that expired before it got there, where a watch that counted the marker at its
// start would wait for it for good.
const nonceMarkerTTL = time.Second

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

// heldNonce is the nonce msg, the newest message on a nonce key's subject, holds, and whether it
// holds one: a message that deletes or purges its key (kvOperationHeader) holds none.
func heldNonce(msg bus.SubjectMessage) (recordedNonce, bool, error) {
	if nats.Header(msg.Header).Get(kvOperationHeader) != "" {
		return recordedNonce{}, false, nil
	}
	value, err := listenerwire.DecodeFanout[listenerwire.FanoutNonce](msg.Data)
	if err != nil {
		return recordedNonce{}, false, fmt.Errorf("nonce key %s at %d: %w", msg.Subject, msg.Sequence, err)
	}
	return recordedNonce{nonce: value.Nonce, settleSeq: value.SettleSeq}, true, nil
}

// readNonces reads every nonce key of partition that holds a value, by the copy or marker id each
// names, at envoy_fanout's leader: each message on the partition's nonce subjects in the stream's
// order, one read each (bus.Client.NextBySubject), until none is left. A key keeps one message, its
// value or the marker that purged it, and a key a later message on its subject purges holds no
// value.
func readNonces(ctx context.Context, client *bus.Client, partition uint32) (map[string]recordedNonce, error) {
	prefix := stateSubject(noncePrefix(partition))
	nonces := map[string]recordedNonce{}
	for next := uint64(1); ; {
		msg, err := client.NextBySubject(ctx, stateStream, prefix+">", next)
		if errors.Is(err, bus.ErrNoMessage) {
			return nonces, nil
		}
		if err != nil {
			return nil, err
		}
		next = msg.Sequence + 1
		n, held, err := heldNonce(msg)
		if err != nil {
			return nil, err
		}
		id := strings.TrimPrefix(msg.Subject, prefix)
		if held {
			nonces[id] = n
		} else {
			delete(nonces, id)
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
// created. The create is a write conditional on the key's subject holding no message, or, where a
// read at the stream's leader finds the key holding no value, on its last message being the one
// read; a key whose subject moved since the read is read again, maxAttempts times in all. A stopped
// owner records nothing and answers its stop.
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
	record := recordedNonce{nonce: nonce, settleSeq: max(source, o.settleFloorLocked())}
	value, err := listenerwire.EncodeFanout(listenerwire.FanoutNonce{Nonce: record.nonce, SettleSeq: record.settleSeq})
	if err != nil {
		return "", err
	}
	// last is the key subject's last sequence while the key holds no value: 0 where the subject
	// holds nothing, else the marker that purged the key.
	var last uint64
	for range maxAttempts {
		_, err := o.h.state.Update(ctx, key, value, last)
		if err == nil {
			o.nonces[id] = record
			return record.nonce, nil
		}
		if !errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
			return "", fmt.Errorf("store: create partition %d's nonce key %s: %w", o.cfg.Partition, key, err)
		}
		msg, err := o.h.client.LastBySubject(ctx, stateStream, stateSubject(key))
		if errors.Is(err, bus.ErrNoMessage) {
			last = 0
			continue
		}
		if err != nil {
			return "", fmt.Errorf("store: read partition %d's nonce key %s: %w", o.cfg.Partition, key, err)
		}
		held, ok, err := heldNonce(msg)
		if err != nil {
			return "", fmt.Errorf("store: partition %d's %w", o.cfg.Partition, err)
		}
		if ok {
			o.nonces[id] = held
			return held.nonce, nil
		}
		last = msg.Sequence
	}
	return "", fmt.Errorf("store: create partition %d's nonce key %s: its subject moved under each of %d writes", o.cfg.Partition, key, maxAttempts)
}

// purgeSettledNoncesLocked purges each nonce key whose settle_seq the accepted checkpoint reaches,
// by a marker that leaves the stream nonceMarkerTTL after it is stored, in state batches of at most
// maxBatchMessages markers, each message conditional on the owner key's revision as every state
// batch's is, and forgets each key it purged. A batch the stream does not commit stops the owner; a
// settled key it leaves is purged by the first commit of the owner that reads it at its activation.
func (o *Owner) purgeSettledNoncesLocked(ctx context.Context) error {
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
			entries[i] = batchEntry{key: NonceKey(o.cfg.Partition, id), purgeTTL: nonceMarkerTTL}
		}
		if err := commitBatch(ctx, o.h.js, stateSubject(OwnerKey(o.cfg.Partition)), o.revision, entries); err != nil {
			return o.stopLocked(ErrStateWriteRefused, fmt.Errorf("purge the nonce keys the checkpoint at %d settled: %w", o.accepted, err))
		}
		for _, id := range chunk {
			delete(o.nonces, id)
		}
	}
	return nil
}
