package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The owner's own mark keys of envoy_fanout. Each write and purge of a mark key goes through the
// owner, fenced on its owner key, so no owner the partition was taken from writes one: a write is
// one atomic batch of the key conditioned on its own last sequence and the key again conditioned
// on the owner key's revision (WriteOwnKey), in the form of a nonce key's create; a purge is one
// batch of the key's purge marker conditioned on the key's revision and the owner's record written
// again at its revision (PurgeOwnKey), since nats-server v2.15.4 accepts a roll-up in an atomic batch
// only as the first message of its subject (server/jetstream_batching.go); and a key whose revision
// cannot be read is purged by its marker conditioned on the owner key alone (PurgeUnreadableKey).
// The gate the owner records once it has settled its partition's sessions is written into its
// owner key (RecordGate), so the owner's revision moves with it.

// Revision is the owner key's revision the owner holds: the sequence of its last write of the key,
// which a listing of its own keys (Marks.ListOwn) takes no page below.
func (o *Owner) Revision() uint64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.revision
}

// WriteOwnKey writes value to key, one of the partition's mark keys of envoy_fanout (ownMarkKey),
// conditioned on key's last sequence being last, and answers the sequence the stream stored it at.
// The write is one atomic batch (commitBatchSequence) of key conditioned on its own last sequence
// and key again conditioned on the owner key at the owner's revision, so the stream refuses it where
// either moved. A last of 0 is a create, which goes through the expect-empty guard
// (bus.CreateIfAbsent), so its batch expects the last sequence the stream's leader holds on key, 0
// or a purge marker's: a value the guard finds is bus.ErrSubjectExists, and a record the leader
// lists and cannot read ErrKeyUnavailable, each writing nothing.
//
// A batch that fails reads the owner key at envoy_fanout's leader (judgeLocked): another revision
// there stops the owner superseded (ErrStateWriteRefused); the owner's own and a refusal of key's
// condition is bus.ErrWrongLastSequence, which a create answers only after its guard read key again
// maxAttempts times; any other failure, an answer lost among them, is ErrWriteUnavailable, since the
// write may have landed. A stopped owner writes nothing and answers its stop, and one whose replica's
// clock skew holds its writes answers the hold.
func (o *Owner) WriteOwnKey(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if err := o.ownMarkKey(key); err != nil {
		return 0, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.writableLocked(); err != nil {
		return 0, err
	}
	what := fmt.Sprintf("write partition %d's %s at %d", o.cfg.Partition, key, last)
	write := func(ctx context.Context, last uint64) (uint64, error) {
		return o.commitOwnBatchLocked(ctx, []batchEntry{{key: key, value: value, last: &last}, {key: key, value: value}})
	}
	if last != 0 {
		seq, err := write(ctx, last)
		if err != nil {
			return 0, o.judgeLocked(ctx, what, err)
		}
		return seq, nil
	}
	what = fmt.Sprintf("create partition %d's %s", o.cfg.Partition, key)
	for range maxAttempts {
		seq, err := bus.CreateIfAbsent(ctx, o.h.api, stateStream, stateSubject(key), guardWriter, write)
		switch {
		case err == nil:
			return seq, nil
		case errors.Is(err, bus.ErrSubjectExists):
			return 0, fmt.Errorf("store: %s: %w", what, err)
		case errors.Is(err, bus.ErrUnreadableSubject):
			return 0, keyUnavailable(o.log, stateStream, key, err)
		}
		if err := o.judgeLocked(ctx, what, err); !errors.Is(err, bus.ErrWrongLastSequence) {
			return 0, err
		}
	}
	return 0, fmt.Errorf("store: %s: %w: its subject moved under each of %d writes", what, bus.ErrWrongLastSequence, maxAttempts)
}

// PurgeOwnKey purges key, a markcopy.<sid>, markheld.<sid> or answered.* key of envoy_fanout,
// conditioned on key's last sequence being last, the revision its caller read, and answers the
// owner key's revision the purge's batch commits at. The batch (commitBatchSequence) is key's purge
// marker, which leaves the stream nonceMarkerTTL after it is stored, conditioned on last, then the
// owner's record written again to its owner key conditioned on the owner's revision, its commit, so
// the owner's revision moves with the purge and the owner key's stored headers stay those of a
// batch's owner-key write.
//
// A batch that fails reads the owner key at envoy_fanout's leader: the owner's own record, of its
// term and holder, at a later revision than the owner's is the purge landed with its answer lost,
// and the owner takes that revision, so its next state batch is fenced on it; the commit of a batch
// whose answer was lost that lands after that read stops the owner at its next refused batch, as
// any batch's does. Otherwise it is judged as WriteOwnKey judges a failed write (judgeLocked).
func (o *Owner) PurgeOwnKey(ctx context.Context, key string, last uint64) (uint64, error) {
	if err := purgeableKey(key); err != nil {
		return 0, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.writableLocked(); err != nil {
		return 0, err
	}
	record, err := listenerwire.EncodeFanout(o.record)
	if err != nil {
		return 0, err
	}
	revision := o.revision
	seq, err := o.commitOwnBatchLocked(ctx, []batchEntry{
		{key: key, purgeTTL: nonceMarkerTTL, last: &last},
		{key: OwnerKey(o.cfg.Partition), value: record, last: &revision},
	})
	if err == nil {
		o.revision = seq
		return seq, nil
	}
	what := fmt.Sprintf("purge partition %d's %s at %d", o.cfg.Partition, key, last)
	read, readErr := bus.ReadSubjectMessage(ctx, o.h.api, stateStream, stateSubject(OwnerKey(o.cfg.Partition)), guardWriter)
	if readErr == nil && read.Read.Listed && !read.Read.Marker && read.Read.Seq > o.revision && bytes.Equal(read.Message.Data, record) {
		o.log.Warn("a purge's batch answer was lost and the owner key holds the owner's record past its revision; the owner takes that revision",
			"partition", o.cfg.Partition, "term", o.term, "key", key, "revision", o.revision, "found", read.Read.Seq, "error", err)
		o.revision = read.Read.Seq
		return o.revision, nil
	}
	return 0, o.judgeReadLocked(what, err, read, readErr)
}

// PurgeUnreadableKey purges key, partition 0's marks-identity, ends-identity of envoy_fanout or
// wake-key, whose revision cannot be read, by one purge marker conditioned on the owner key alone,
// and answers the sequence the marker is stored at. A failed purge is judged as a failed write
// (judgeLocked), and the purge, which no revision conditions, is made again by its caller.
func (o *Owner) PurgeUnreadableKey(ctx context.Context, key string) (uint64, error) {
	if o.cfg.Partition != 0 || !slices.Contains([]string{native.MarksIdentityKey, native.EndsIdentityKey, native.WakeKeyKey}, key) {
		return 0, fmt.Errorf("store: %s is no key of partition 0's that a purge of an unreadable key takes, for partition %d", key, o.cfg.Partition)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.writableLocked(); err != nil {
		return 0, err
	}
	seq, err := o.commitOwnBatchLocked(ctx, []batchEntry{{key: key, purgeTTL: nonceMarkerTTL}})
	if err != nil {
		return 0, o.judgeLocked(ctx, fmt.Sprintf("purge partition %d's unreadable %s", o.cfg.Partition, key), err)
	}
	return seq, nil
}

// RecordGate records gate in the owner key under the owner's term: the owner's record as it stands,
// its holder, phase, damage and every fence sequence kept, with gate, its term set to the owner's,
// written by compare-and-set on the owner's revision (writeRecordLocked), and taken as the owner's
// record once the write is acknowledged. It takes the owner's lock alone, never cleanupMu, so a fence
// refresh that waits for room (installLocked), which lets the lock go while it waits, never holds a
// gate back; the refresh then writes the gate on with its own record (refreshStores). A write the
// revision refuses stops the owner superseded (ErrStateWriteRefused). A stopped owner records
// nothing and answers its stop, and one whose replica's clock skew holds its writes answers the
// hold.
func (o *Owner) RecordGate(ctx context.Context, gate listenerwire.FanoutGate) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.writableLocked(); err != nil {
		return err
	}
	record := o.record
	gate.Term = o.term
	record.Gate = &gate
	if err := o.writeRecordLocked(ctx, record); err != nil {
		if errors.Is(err, ErrSuperseded) {
			return o.stopLocked(ErrStateWriteRefused, fmt.Errorf("record the gate: %w", err))
		}
		return fmt.Errorf("store: record partition %d's gate: %w", o.cfg.Partition, err)
	}
	o.record = record
	return nil
}

// writableLocked is the owner's stop, or its replica's clock-skew hold, nil where it may write.
func (o *Owner) writableLocked() error {
	if stop := o.stopped.Load(); stop != nil {
		return stop
	}
	return o.cfg.ClockSkew.Held()
}

// commitOwnBatchLocked commits entries as one state batch conditioned on the owner's revision
// (commitBatchSequence), waiting js's DefaultTimeout at most for its answer, so the read that judges
// a batch with no answer is made within ctx.
func (o *Owner) commitOwnBatchLocked(ctx context.Context, entries []batchEntry) (uint64, error) {
	attempt, cancel := context.WithTimeout(ctx, o.h.js.Options().DefaultTimeout)
	defer cancel()
	return commitBatchSequence(attempt, o.h.js, stateSubject(OwnerKey(o.cfg.Partition)), o.revision, entries)
}

// judgeLocked judges err, the failure of a batch what names, by the owner key read at
// envoy_fanout's leader through the guard (judgeReadLocked).
func (o *Owner) judgeLocked(ctx context.Context, what string, err error) error {
	read, readErr := bus.ReadSubjectMessage(ctx, o.h.api, stateStream, stateSubject(OwnerKey(o.cfg.Partition)), guardWriter)
	return o.judgeReadLocked(what, err, read, readErr)
}

// judgeReadLocked judges err, the failure of a batch what names, by read, the owner key read after
// it: another revision or value there, or none, stops the owner superseded (ErrStateWriteRefused);
// with the owner's own record there, a refusal of the batch's own condition is
// bus.ErrWrongLastSequence, and any other failure, or a read that decides nothing, is
// ErrWriteUnavailable.
func (o *Owner) judgeReadLocked(what string, err error, read bus.SubjectMessageRead, readErr error) error {
	key := OwnerKey(o.cfg.Partition)
	switch {
	case errors.Is(readErr, bus.ErrUnreadableSubject):
		return fmt.Errorf("store: %s: %w: the batch failed: %w, and %w", what, ErrWriteUnavailable, err, keyUnavailable(o.log, stateStream, key, readErr))
	case readErr != nil:
		return fmt.Errorf("store: %s: %w: the batch failed: %w, and the owner key's read failed: %w", what, ErrWriteUnavailable, err, readErr)
	case !o.holdsOwnerKeyLocked(read):
		return o.stopLocked(ErrStateWriteRefused, fmt.Errorf("%s: the owner key moved past revision %d: %w: %w", what, o.revision, ErrSuperseded, err))
	case wrongStateRevision(err):
		return fmt.Errorf("store: %s: %w: %w", what, bus.ErrWrongLastSequence, err)
	}
	return fmt.Errorf("store: %s: %w: %w", what, ErrWriteUnavailable, err)
}

// ownMarkKey refuses key unless it is one of the partition's mark keys of envoy_fanout: a
// markcopy.<sid>, markheld.<sid> or answered.<owner>.<sid> key (its .op form among them), the
// partition's marks-repair.<partition>, and partition 0's wake-key, identity records,
// marks-reconciled and marks-repair.
func (o *Owner) ownMarkKey(key string) error {
	if purgeableKey(key) == nil || key == native.MarksRepairKeyPrefix+listenerwire.PartitionToken(o.cfg.Partition) {
		return nil
	}
	if o.cfg.Partition == 0 && slices.Contains([]string{native.WakeKeyKey, native.MarksIdentityKey, native.EndsIdentityKey, native.MarksReconciledKey, native.MarksRepairKey}, key) {
		return nil
	}
	return fmt.Errorf("store: %q is no mark key of partition %d's in envoy_fanout", key, o.cfg.Partition)
}

// purgeableKey refuses key unless it is a markcopy.<sid>, markheld.<sid> or answered.* key, the
// mark keys a purge of the owner's removes.
func purgeableKey(key string) error {
	for _, prefix := range []string{native.MarkCopyKeyPrefix, native.MarkHeldKeyPrefix} {
		if sid, ok := strings.CutPrefix(key, prefix); ok && sid != "" && !strings.Contains(sid, ".") && validKey(key) {
			return nil
		}
	}
	if rest, ok := strings.CutPrefix(key, native.AnsweredKeyPrefix); ok {
		if _, err := native.ParseEndKey(native.EndKeyPrefix + rest); err == nil {
			return nil
		}
	}
	return fmt.Errorf("store: %q is no markcopy.<sid>, markheld.<sid> or answered.* key of envoy_fanout", key)
}
