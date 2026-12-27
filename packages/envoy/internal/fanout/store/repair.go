package store

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/listenerwire"
)

// maxRepairKeys is the most keys a state-only batch of a repair carries (CommitRepair): below the
// 999 one state batch carries beside its checkpoint, as the arms' split commits take.
const maxRepairKeys = 900

// WitnessRepair witnesses the partition's checkpoint as WitnessCheckpoint does, for the read of
// the state keys a recovery in place found (ReadState), and answers the sequence its rewrite was
// stored at. First, under the same hold of the owner's writes, it drops the progress no batch has
// committed, as Rewind does: a batch queued before a restore of envoy_fanout that a commit or a
// checkpoint tick flushed after the witness would carry a checkpoint past the state the read
// found, while the owner's arm, which advances only after a commit, recomputes all of it. It keeps
// the committed checkpoint and the visibility floors. A stopped owner witnesses nothing, nor does
// one the replica's clock skew holds (ClockSkew.Held). A read the rewrite cannot witness is
// ErrUndecided, as WitnessCheckpoint's is; a witness serves one read, and the next read takes a new
// one, since envoy_fanout keeps one value of each key and a later write of the checkpoint takes the
// witness away.
func (o *Owner) WitnessRepair(ctx context.Context) (uint64, error) {
	o.writes.Lock()
	defer o.writes.Unlock()
	if stop := o.stopped.Load(); stop != nil {
		return 0, stop
	}
	if err := o.cfg.ClockSkew.Held(); err != nil {
		return 0, err
	}
	o.mu.Lock()
	o.pending = nil
	o.mu.Unlock()
	_, witness, err := witnessCheckpoint(ctx, o.h, o.log, o.cfg.Partition, o.revision, nil, "")
	return witness, err
}

// CommitRepair commits checkpoint with state, the keys the owner's arm writes so that the
// partition's context, authority and wake keys hold what its state holds, over restored, those keys
// as a read witnessed after a recovery in place found them (WitnessRepair, ReadState): its ordinary
// changes, with the writes and purges the restore made owed. It adds each visibility floor the
// owner stored (AuthorityWriter.storeFloors) on a key state does not write: the floor on
// restored's value of the key, or on a value of the project's floor alone where restored holds none
// that decodes, where that differs from restored's value. Every key, the floors among them, is
// checked as Advance checks it, and every message built, before the first batch is sent. It
// answers false, and sends nothing, where no key is owed and checkpointChanged is false; otherwise
// it commits checkpoint, even where only state changed.
//
// In ascending order of key, maxRepairKeys keys at a time go first, in batches of state alone,
// while more than maxRepairKeys remain, each conditional on the owner key as every batch is, which
// move neither the checkpoint nor the committed progress; the rest goes with checkpoint in one
// batch through Advance's checks and Checkpoint's commit. The owner's stop and its clock skew are
// read again before each batch. It holds the owner's writes from its first batch to its last, so
// no readiness put, checkpoint tick or floor store comes between them, and a fence refresh
// (RefreshFences) waits for all of them: the state-only batches, the last batch, the purges of the
// nonce keys its checkpoint settles, in batches of at most maxBatchMessages keys, and a recovery
// point where one is due (Checkpoint). Each makes at most maxAttempts sends, each waiting up to
// stateBatchRequestWait for each of its two requests and then for a read of the owner key
// (commitOwnedLocked). A batch that fails answers as Checkpoint's does; where the last one fails,
// its progress leaves the pending progress, so no checkpoint tick commits it behind the arm, which
// commits the repair again from its own state.
func (o *Owner) CommitRepair(ctx context.Context, checkpoint listenerwire.FanoutCheckpoint, state, restored map[string][]byte, checkpointChanged bool) (bool, error) {
	o.writes.Lock()
	defer o.writes.Unlock()
	writes, entries, err := o.repairWrites(checkpoint, state, restored)
	if err != nil {
		return false, err
	}
	if len(writes) == 0 && !checkpointChanged {
		return false, nil
	}
	keys := slices.Sorted(maps.Keys(writes))
	for ; len(keys) > maxRepairKeys; keys = keys[maxRepairKeys:] {
		prefix := make([]batchEntry, 0, maxRepairKeys)
		for _, key := range keys[:maxRepairKeys] {
			prefix = append(prefix, entries[key])
		}
		if stop := o.stopped.Load(); stop != nil {
			return false, stop
		}
		if err := o.cfg.ClockSkew.Held(); err != nil {
			return false, err
		}
		if err := o.commitOwnedLocked(ctx, "commit a repair's state", prefix); err != nil {
			return false, err
		}
	}
	last := make(map[string][]byte, len(keys))
	for _, key := range keys {
		last[key] = writes[key]
	}
	o.mu.Lock()
	queued, err := o.advanceLocked(checkpoint, last)
	o.mu.Unlock()
	if err != nil {
		return false, err
	}
	if err := o.checkpointLocked(ctx); err != nil {
		o.mu.Lock()
		if i := slices.Index(o.pending, queued); i >= 0 {
			o.pending = slices.Delete(o.pending, i, i+1)
		}
		o.mu.Unlock()
		return false, err
	}
	return true, nil
}

// repairWrites are CommitRepair's keys, state with the floor targets it adds, and each key's
// message, once checkpoint and every key pass Advance's checks.
func (o *Owner) repairWrites(checkpoint listenerwire.FanoutCheckpoint, state, restored map[string][]byte) (map[string][]byte, map[string]batchEntry, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if stop := o.stopped.Load(); stop != nil {
		return nil, nil, stop
	}
	if err := o.cfg.ClockSkew.Held(); err != nil {
		return nil, nil, err
	}
	writes := make(map[string][]byte, len(state))
	maps.Copy(writes, state)
	for key, f := range o.floors {
		if _, ok := writes[key]; ok {
			continue
		}
		value, err := o.floorTarget(key, f, restored[key])
		if err != nil {
			return nil, nil, err
		}
		if !bytes.Equal(value, restored[key]) {
			writes[key] = value
		}
	}
	if err := o.checkAdvanceLocked(checkpoint, writes); err != nil {
		return nil, nil, err
	}
	entries := make(map[string]batchEntry, len(writes))
	for key, value := range writes {
		entry, err := o.stateEntryLocked(key, value)
		if err != nil {
			return nil, nil, err
		}
		entries[key] = entry
	}
	return writes, entries, nil
}

// floorTarget is f on restored, the value a read found at key, or on the project's value of the
// floor alone where restored does not decode as a project's authority.
func (o *Owner) floorTarget(key string, f floor, restored []byte) ([]byte, error) {
	state, err := listenerwire.DecodeFanout[listenerwire.FanoutAuthorityState](restored)
	if err != nil {
		state = listenerwire.FanoutAuthorityState{Project: strings.TrimPrefix(key, AuthorityKey(o.cfg.Partition, "")), Keys: []string{}}
	}
	f.onto(&state)
	return listenerwire.EncodeFanout(state)
}
