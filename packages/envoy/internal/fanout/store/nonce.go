package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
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
// Creation is one atomic two-message batch: the first message requires the key subject's observed
// last sequence and the second the owner key's revision. A former owner therefore creates no key
// after a successor's compare-and-set on the owner key, and an existing nonce is reused, never
// replaced. The owner purges the key, in a state batch the owner key's
// revision conditions, once a checkpoint it committed reaches the key's owning source, which its
// settle_seq holds: the source whose processing owed the re-store has settled then, and no owner
// writes that copy or marker again. An owner processes its partition's sources in order and
// advances its checkpoint to each once every write of it is stored, so the owning source is above
// the checkpoint in force when the nonce is recorded. The owning source is the source whose
// processing owes the write, never an older source the write names: the source the arm hands the
// writer with the write, the registration for each copy and marker of its backfill, and for each
// write of a rebuild the later of that and the first source past the rebuild's end as far as the
// rebuild knows it (Recovery), which no commit during the rebuild reaches while the write is still
// owed. A write that no source owns, as a live owner's retention marker, takes one above the
// checkpoint in force.
//
// The purge marker carries Nats-TTL nonceMarkerTTL, so envoy_fanout, which has no age limit, keeps
// nothing of a settled key: the marker rolls up the key's subject, so each replica drops the key's
// value as it applies the marker, in the stream's order, and the marker then leaves on its own.
//
// nonceMarkerTTL is one second, the shortest a stream takes: nats-server v2.15.1 refuses a shorter
// one (server/stream.go parseMessageTTL) and reads a TTL of 0 as none. A marker that expires
// between a takeover's listing of the partition's keys and its chunk reads makes a chunk miss a
// listed subject, so the takeover refuses that snapshot and lists again; the owner key's fence
// lets no other writer add markers, so the second listing holds.
const nonceMarkerTTL = time.Second

// NonceKey is the key of envoy_fanout that holds the nonce of partition's re-store of the copy or
// marker copyID (listenerwire.FanoutNonce).
func NonceKey(partition uint32, copyID string) string {
	return noncePrefix(partition) + copyID
}

// noncePrefix is the start of each of partition's nonce keys, before the copy or marker id.
func noncePrefix(partition uint32) string {
	return "nonce." + listenerwire.PartitionToken(partition) + "."
}

// recordedNonce is one nonce key's value: the nonce, and its owning source, which a committed
// checkpoint must reach to settle it.
type recordedNonce struct {
	nonce  string
	owning uint64
	writer RecipientWriter
	cursor RecipientCursor
	value listenerwire.FanoutNonce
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
	record := recordedNonce{nonce: value.Nonce, owning: value.SettleSeq, value: value}
	if value.SourceSeq != nil {
		record.cursor = RecipientCursor{Source: protocol.Position{StreamID: value.SourceStreamID, Seq: *value.SourceSeq}, Phase: value.Phase, MailboxHash: value.MailboxHash}
	}
	return record, true, nil
}

// settleFloorLocked is one above the checkpoint in force, the pending one or else the accepted one:
// the owning source of a nonce recorded now for a write that no source owns.
func (o *Owner) settleFloorLocked() uint64 {
	if n := len(o.pending); n > 0 {
		return o.pending[n-1].sourceSeq + 1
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

var errNonceGated = fmt.Errorf("%w: the write under another nonce key the partition recorded is unconfirmed", ErrUndecided)

func (o *Owner) confirmNonce(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.unconfirmed, id)
}

// recordNonce records nonce as the nonce of a re-store of id, a copy or marker the source at owning
// owns (0 where no source owns it), by creating its key before it returns, and answers the nonce in
// force: nonce, or the one a key of id already holds, which another activation of the partition
// created. The partition creates no new nonce key while the write under another nonce this owner
// recorded is unconfirmed (confirmNonce): it answers ErrUndecided, so the writer that met the
// foreign duplicate stores again later and writes that need no nonce go on, and the owner holds at
// most one unconfirmed nonce write. Creation goes through the expect-empty guard
// (bus.CreateIfAbsent), so its batch expects the last sequence envoy_fanout's leader holds on the
// key, 0 or a purge marker's, and commits only when that and this owner's revision remain current;
// it holds the owner's fence lock shared, so no write of the owner key moves the revision under it,
// and waits for no state batch. A value the guard finds is read and taken; a record the leader
// lists and cannot read writes nothing and answers ErrKeyUnavailable, and the owner goes on; a
// refused batch reads the owner key and stops the owner where another revision holds it. Each
// attempt reads again, maxAttempts times in all. A stopped owner records nothing and answers its
// stop.
func (o *Owner) recordNonce(ctx context.Context, id, nonce string, owning uint64, writer RecipientWriter, cursor RecipientCursor) (string, error) {
	o.fences.RLock()
	defer o.fences.RUnlock()
	o.mu.Lock()
	if stop := o.stopped.Load(); stop != nil {
		o.mu.Unlock()
		return "", stop
	}
	if n, ok := o.nonces[id]; ok {
		o.mu.Unlock()
		return n.nonce, nil
	}
	if o.cfg.RecipientCursor && len(o.nonces) >= o.cfg.NonceBatch {
		for _, recorded := range o.nonces {
			if o.recipientSettledLocked(recorded, false) {
				o.nonceRoomShort = true
				o.mu.Unlock()
				return "", fmt.Errorf("store: nonce capacity waits for committed recipient progress: %w", ErrUndecided)
			}
		}
	}
	for other := range o.unconfirmed {
		if other != id {
			o.mu.Unlock()
			return "", fmt.Errorf("store: create partition %d's nonce key of %s: %w", o.cfg.Partition, id, errNonceGated)
		}
	}
	o.unconfirmed[id] = true
	record := recordedNonce{nonce: nonce, owning: owning, writer: writer, cursor: cursor}
	if owning == 0 {
		record.owning = o.settleFloorLocked()
	}
	o.mu.Unlock()
	recorded, err := o.createNonce(ctx, id, record)
	if err != nil {
		o.confirmNonce(id)
	}
	return recorded, err
}

func (o *Owner) createNonce(ctx context.Context, id string, record recordedNonce) (string, error) {
	key := NonceKey(o.cfg.Partition, id)
	record.value.Nonce, record.value.SettleSeq = record.nonce, record.owning
	if o.cfg.RecipientCursor && record.cursor.Source.StreamID != "" {
		seq := record.cursor.Source.Seq
		record.value.SourceStreamID, record.value.SourceSeq = record.cursor.Source.StreamID, &seq
		record.value.Phase, record.value.MailboxHash = record.cursor.Phase, record.cursor.MailboxHash
	}
	value, err := listenerwire.EncodeFanout(record.value)
	if err != nil {
		return "", err
	}
	ownerSubject := stateSubject(OwnerKey(o.cfg.Partition))
	for range maxAttempts {
		create, cancel := context.WithTimeout(ctx, nonceRequestWait)
		_, err := bus.CreateIfAbsent(create, o.h.api, stateStream, stateSubject(key), guardWriter, func(ctx context.Context, last uint64) (uint64, error) {
			return commitBatchSequence(ctx, o.h, ownerSubject, o.revision, []batchEntry{
				{key: key, value: value, last: &last},
				{key: key, value: value},
			})
		})
		cancel()
		switch {
		case err == nil:
			o.keepNonce(id, record)
			return record.nonce, nil
		case errors.Is(err, bus.ErrUnreadableSubject):
			return "", keyUnavailable(o.log, stateStream, key, err)
		case errors.Is(err, bus.ErrSubjectExists):
			msg, found, err := readLast(ctx, o.h, o.log, stateStream, stateSubject(key), key)
			if err != nil {
				return "", fmt.Errorf("store: read partition %d's nonce key %s: %w", o.cfg.Partition, key, err)
			}
			if !found {
				continue
			}
			held, ok, err := heldNonce(msg)
			if err != nil {
				return "", fmt.Errorf("store: partition %d's %w", o.cfg.Partition, err)
			}
			if ok {
				o.keepNonce(id, held)
				return held.nonce, nil
			}
		case wrongStateRevision(err):
			owner, found, ownerErr := readLast(ctx, o.h, o.log, stateStream, ownerSubject, OwnerKey(o.cfg.Partition))
			if ownerErr != nil {
				return "", ownerErr
			}
			if !found || owner.Sequence != o.revision {
				return "", o.stop(ErrStateWriteRefused, ErrSuperseded)
			}
		default:
			return "", fmt.Errorf("store: create partition %d's nonce key %s: %w", o.cfg.Partition, key, err)
		}
	}
	return "", fmt.Errorf("store: create partition %d's nonce key %s: its subject moved under each of %d writes", o.cfg.Partition, key, maxAttempts)
}

func (o *Owner) keepNonce(id string, record recordedNonce) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.nonces[id] = record
	o.noteLiveNoncesLocked()
}

// noteLiveNoncesLocked takes the count of the partition's nonce keys into the most it held at once
// (Peaks).
func (o *Owner) noteLiveNoncesLocked() {
	if n := int64(len(o.nonces)); n > o.liveNonces.Load() {
		o.liveNonces.Store(n)
	}
}

// purgeSettledNoncesLocked purges each nonce key whose owning source the accepted checkpoint reaches,
// by a marker that leaves the stream nonceMarkerTTL after it is stored, in state batches of at most
// maxBatchMessages markers, each message conditional on the owner key's revision as every state
// batch's is (commitOwnedLocked), and forgets each key it purged. A batch that fails stops the
// owner only where a read finds the owner key moved; one answered ErrWriteUnavailable leaves its
// keys and the later chunks to the owner's next commit, and a settled key it leaves is purged by
// the first commit of the owner that reads it at its activation. The keys it holds before, the
// activation's among them at its first commit, and the markers it stores count towards Peaks.
func (o *Owner) purgeSettledNoncesLocked(ctx context.Context) error {
	o.mu.Lock()
	o.noteLiveNoncesLocked()
	accepted := o.accepted
	var settled []string
	for id, n := range o.nonces {
		if !o.cfg.RecipientCursor && n.owning <= accepted || o.cfg.RecipientCursor && o.recipientSettledLocked(n, true) {
			settled = append(settled, id)
		}
	}
	o.mu.Unlock()
	slices.Sort(settled)
	if len(settled) == 0 {
		return nil
	}
	if o.cfg.RecipientCursor {
		if err := o.waitNoncePurge(ctx); err != nil {
			return fmt.Errorf("%w: defer nonce purge until its spacing is proved: %w", ErrWriteUnavailable, err)
		}
	}
	for chunk := range slices.Chunk(settled, maxBatchMessages) {
		entries := make([]batchEntry, len(chunk))
		for i, id := range chunk {
			entries[i] = batchEntry{key: NonceKey(o.cfg.Partition, id), purgeTTL: nonceMarkerTTL}
		}
		if err := o.commitOwnedLocked(ctx, fmt.Sprintf("purge the nonce keys the checkpoint at %d settled", accepted), entries); err != nil {
			return err
		}
		o.mu.Lock()
		for _, id := range chunk {
			delete(o.nonces, id)
			delete(o.unconfirmed, id)
		}
		o.markers.add(o.clock.Now(), nonceMarkerTTL, len(chunk))
		o.mu.Unlock()
		if o.cfg.RecipientCursor {
			o.noteNoncePurge(ctx, NonceKey(o.cfg.Partition, chunk[len(chunk)-1]))
		}
	}
	o.mu.Lock()
	o.nonceRoomShort = false
	o.mu.Unlock()
	return nil
}
