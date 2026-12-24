package rolelease

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// The refusals of the move's steps. Each writes nothing; the move reads again or starts again.
var (
	ErrReadBehind = errors.New("rolelease: the read reflects a stream sequence below the one the step needs")
	ErrNotMoving  = errors.New("rolelease: the generation object is not in a move")
)

// MoveStampPut is step 1's first write, made after the move reads the object moving and before
// its reads: stamp put again with the value read, by compare-and-set on the revision read. Where
// the leader-confirmed read shows no stamp, the put is a create of moving:<generation>:<token>
// with the generation and token of the object copy read.
func MoveStampPut(object GenerationCopy, stamp KeyRead) (Batch, error) {
	if object.Body.State != GenerationMoving {
		return Batch{}, ErrNotMoving
	}
	if value, ok := stamp.value(); ok {
		if _, err := DecodeStamp(StampKey, value); err != nil {
			return Batch{}, err
		}
		return NewBatch(LeaseBucket, []WriteKind{WriteGenerationStamp}, UpdateOp(StampKey, value, stamp.Entry.Revision)), nil
	}
	value, err := EncodeStamp(MovingStamp(object.Body.Generation, object.Token))
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteGenerationStamp}, CreateOp(StampKey, value)), nil
}

// MoveRaise is the rest of step 1. It takes the bucket's leader listing, accepted only where its
// last sequence is at least putAck, the acknowledged sequence of the stamp put, and reads the
// highest generation that a key, or the value of stamp, names apart from the object's own
// generation. When that generation is at or above the object's, or from is not set, it replaces
// the copy read, by one Replace, with the higher of the object's generation and that generation
// plus 1, and from: the highest generation below the new one for which the bucket holds a
// complete key, or 0. It returns the copy that the move continues from: the one it wrote, or the
// one read when a helper resumes a move whose keys name only its own generation and lower ones.
func MoveRaise(ctx context.Context, object Object, read GenerationCopy, putAck uint64, listing Listing) (GenerationCopy, error) {
	if read.Body.State != GenerationMoving {
		return GenerationCopy{}, ErrNotMoving
	}
	if listing.LastSequence < putAck {
		return GenerationCopy{}, ErrReadBehind
	}
	generation := read.Body.Generation
	var highest uint64
	var completes []uint64
	for _, entry := range listing.Entries {
		info, err := ParseKey(entry.Key)
		if err != nil {
			return GenerationCopy{}, err
		}
		named := info.Generation
		switch {
		case info.Kind == KindStamp && !entry.Deleted:
			stamp, err := DecodeStamp(entry.Key, entry.Value)
			if err != nil {
				return GenerationCopy{}, err
			}
			named = stamp.Generation
		case info.Kind == KindComplete && !entry.Deleted:
			if _, err := DecodeComplete(entry.Key, entry.Value); err != nil {
				return GenerationCopy{}, err
			}
			completes = append(completes, info.Generation)
		}
		if named != generation {
			highest = max(highest, named)
		}
	}
	if highest < generation && read.Body.From != nil {
		return read, nil
	}
	next := read.Body
	next.Generation = max(generation, highest+1)
	var from uint64
	for _, complete := range completes {
		if complete < next.Generation {
			from = max(from, complete)
		}
	}
	next.From = &from
	return object.Replace(ctx, read, next)
}

// MoveStampMoving is step 2: stamp written as moving:<generation>:<token> of the copy that step 1
// returned, by compare-and-set on the stamp's revision. From its acknowledgement on, no replica of
// an older generation answers a write.
func MoveStampMoving(copy GenerationCopy, stampRevision uint64) (Batch, error) {
	if err := checkMoveCopy(copy); err != nil {
		return Batch{}, err
	}
	value, err := EncodeStamp(MovingStamp(copy.Body.Generation, copy.Token))
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteGenerationStamp}, UpdateOp(StampKey, value, stampRevision)), nil
}

// CopyPlan is step 3's copy of the source generation into the move's generation: one batch of
// creates for each record that the new generation still lacks, and the lease keys of the source's
// Activating values, which the move aborts for a retry by their mover by carrying nothing of them.
type CopyPlan struct {
	Batches []Batch
	Aborted []string
}

// MoveCopy decides step 3 from one leader listing of the keys of the source generation, the
// copy's from, and of the move's generation, accepted only where its last sequence is at least
// movingAck, the acknowledged sequence of step 2's moving stamp. It carries each Active lease
// whole, ClaimedAt included, with the generation of its pair and of its input owners' pair set to
// the move's generation and the count kept, so no pair granted before the move is served after
// it; each unsettled SEND record (accepting, stored or uncertain) and every CONTROL record byte
// for byte, a stored canonical or converted record with the index key derived from it, first in
// the record's batch; and the import groups and the coverage record of each role whose lease it
// carries. It carries no Activating value, no ctl key, no index key of the source and no settled
// or terminal SEND record. It writes fwd.<generation> with the count of the copied open
// legacy-form forwards, never the source's stored count: an unswitched record takes at as its
// barrier, and a switched one keeps its switch. A malformed source key or value refuses the whole
// copy.
func MoveCopy(copy GenerationCopy, movingAck uint64, listing Listing, at time.Time) (CopyPlan, error) {
	if err := checkMoveCopy(copy); err != nil {
		return CopyPlan{}, err
	}
	if listing.LastSequence < movingAck {
		return CopyPlan{}, ErrReadBehind
	}
	to, from := copy.Body.Generation, *copy.Body.From
	if from == 0 {
		return CopyPlan{}, nil
	}
	type sourceKey struct {
		info  KeyInfo
		value []byte
	}
	present := map[string]bool{}
	var source []sourceKey
	for _, entry := range listing.Entries {
		info, err := ParseKey(entry.Key)
		if err != nil {
			return CopyPlan{}, err
		}
		switch {
		case entry.Deleted:
		case info.Generation == to:
			present[entry.Key] = true
		case info.Generation == from:
			source = append(source, sourceKey{info, entry.Value})
		}
	}
	plan := copyPlan{present: present}
	carried := map[string]bool{}
	for _, s := range source {
		if s.info.Kind != KindLease {
			continue
		}
		lease, err := DecodeLease(s.info.Key, s.value)
		if err != nil {
			return CopyPlan{}, err
		}
		if lease.Activating != nil {
			plan.Aborted = append(plan.Aborted, s.info.Key)
			continue
		}
		carried[lease.Role] = true
		lease.Generation = to
		lease.Active.Pair.Generation = to
		for _, state := range lease.Active.Projects {
			if state.Owner != nil {
				state.Owner.Pair = lease.Active.Pair
			}
		}
		key, err := lease.Key()
		if err != nil {
			return CopyPlan{}, err
		}
		value, err := EncodeLease(lease)
		if err != nil {
			return CopyPlan{}, err
		}
		plan.create(CreateOp(key, value))
	}
	var forward *ForwardRecord
	var outstanding uint64
	for _, s := range source {
		switch s.info.Kind {
		case KindAdmission:
			record, err := DecodeAdmissionRecord(s.info.Key, s.value)
			if err != nil {
				return CopyPlan{}, err
			}
			send := record.Send
			if send != nil && send.State != SendAccepting && send.State != SendStored && send.State != SendUncertain {
				continue
			}
			info := s.info
			info.Generation = to
			key, err := FormatKey(info)
			if err != nil {
				return CopyPlan{}, err
			}
			var ops []KeyOp
			if send != nil && send.State == SendStored && (send.Path == PathCanonical || send.Converted()) {
				index, err := FormatKey(KeyInfo{Kind: KindIndex, Generation: to, Role: send.Role, Project: send.Project, Sequence: send.Copy.Sequence})
				if err != nil {
					return CopyPlan{}, err
				}
				value, err := EncodeIndexEntry(index, IndexEntry{Admission: key})
				if err != nil {
					return CopyPlan{}, err
				}
				ops = append(ops, CreateOp(index, value))
			}
			if send != nil && openLegacyForward(*send) {
				outstanding++
			}
			plan.create(append(ops, CreateOp(key, s.value))...)
		case KindImportGroup, KindImportCoverage:
			if !carried[s.info.Role] {
				continue
			}
			key, value, _, err := CopyRecordToGeneration(s.info.Key, s.value, to)
			if err != nil {
				return CopyPlan{}, err
			}
			plan.create(CreateOp(key, value))
		case KindForward:
			record, err := DecodeForwardRecord(s.info.Key, s.value)
			if err != nil {
				return CopyPlan{}, err
			}
			forward = &record
		}
	}
	if forward != nil || outstanding > 0 {
		key, err := FormatKey(KeyInfo{Kind: KindForward, Generation: to})
		if err != nil {
			return CopyPlan{}, err
		}
		next := ForwardRecord{Generation: to, Barrier: at, Outstanding: outstanding}
		if forward != nil {
			next.Evidence = forward.Evidence
			if forward.Switched() {
				next.Barrier, next.SwitchedAt = forward.Barrier, forward.SwitchedAt
			}
		}
		value, err := EncodeForwardRecord(key, next)
		if err != nil {
			return CopyPlan{}, err
		}
		plan.create(CreateOp(key, value))
	}
	return plan.CopyPlan, nil
}

type copyPlan struct {
	CopyPlan
	present map[string]bool
}

func (p *copyPlan) create(ops ...KeyOp) {
	var absent []KeyOp
	for _, op := range ops {
		if !p.present[op.Key] {
			absent = append(absent, op)
		}
	}
	if len(absent) > 0 {
		p.Batches = append(p.Batches, NewBatch(LeaseBucket, []WriteKind{WriteGenerationCopy}, absent...))
	}
}

func openLegacyForward(send SendRecord) bool {
	return send.Path == PathAction && send.Action != nil && send.Action.Kind == ActionForward && send.Action.IDForm == ForwardIDLegacy &&
		!send.Converted() && (send.State == SendAccepting || send.State == SendUncertain)
}

// MoveComplete is step 4's first write, made once every batch of step 3 has landed:
// complete.<generation> naming the copy's from, by a create. It is nil when the key already holds
// this move's value, and refuses any other value.
func MoveComplete(copy GenerationCopy, complete KeyRead) (*Batch, error) {
	if err := checkMoveCopy(copy); err != nil {
		return nil, err
	}
	key, err := CompleteKey(copy.Body.Generation)
	if err != nil {
		return nil, err
	}
	want := Complete{Generation: copy.Body.Generation, From: *copy.Body.From}
	if value, ok := complete.value(); ok {
		got, err := DecodeComplete(key, value)
		if err != nil {
			return nil, err
		}
		if got != want {
			return nil, fmt.Errorf("rolelease: %s names from %d, and the move copies from %d", key, got.From, want.From)
		}
		return nil, nil
	}
	value, err := EncodeComplete(want)
	if err != nil {
		return nil, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteGenerationComplete}, CreateOp(key, value))
	return &batch, nil
}

// MoveServingStamp is step 4's second write: stamp written as serving:<generation>:<token>:<nonce>
// with the attempt's own 128-bit nonce, by compare-and-set on the stamp's revision. It returns the
// stamp, which step 5 writes to the object. Each attempt draws a new nonce, so no helper's late
// write puts back the stamp of the attempt that won the object.
func MoveServingStamp(copy GenerationCopy, stampRevision uint64, nonce string) (Batch, Stamp, error) {
	if err := checkMoveCopy(copy); err != nil {
		return Batch{}, Stamp{}, err
	}
	stamp := ServingStamp(copy.Body.Generation, copy.Token, nonce)
	value, err := EncodeStamp(stamp)
	if err != nil {
		return Batch{}, Stamp{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteGenerationStamp}, UpdateOp(StampKey, value, stampRevision)), stamp, nil
}

// MoveServe is step 5: the object's state serving with the stamp that step 4 acknowledged, by one
// Replace of the copy that the move continued from. Only after it returns does the replica serve;
// a failed Replace restarts the attempt.
func MoveServe(ctx context.Context, object Object, copy GenerationCopy, serving Stamp) (GenerationCopy, error) {
	if err := checkMoveCopy(copy); err != nil {
		return GenerationCopy{}, err
	}
	if serving.State != GenerationServing || serving.Generation != copy.Body.Generation || serving.Token != copy.Token {
		return GenerationCopy{}, fmt.Errorf("rolelease: the stamp %s is not a serving stamp of the copy at generation %d, token %q", serving, copy.Body.Generation, copy.Token)
	}
	next := copy.Body
	text := serving.String()
	next.State, next.Stamp = GenerationServing, &text
	return object.Replace(ctx, copy, next)
}

func checkMoveCopy(copy GenerationCopy) error {
	switch {
	case copy.Body.State != GenerationMoving:
		return ErrNotMoving
	case copy.Body.From == nil:
		return fmt.Errorf("%w: from is not set, so step 1 has not run", ErrNotMoving)
	}
	return nil
}

// RightToAnswer is the decision on a replica's answer to, or act on, one lease write.
type RightToAnswer string

// The decisions: answer, read stamp again, or end the attempt and start again.
const (
	AnswerPermitted  RightToAnswer = "permitted"
	AnswerReadAgain  RightToAnswer = "read_again"
	AnswerEndAttempt RightToAnswer = "end_attempt"
)

// DecideRightToAnswer decides a replica's answer to a lease write acknowledged at writeAck, from
// the read of stamp that follows the write: one multi_last direct get whose Entry.UpTo is its
// Nats-UpTo-Sequence. A read below writeAck, or a 404, permits nothing and asks for another read,
// since in a serving generation stamp stands from step 4 of its move on. An accepted read permits
// the answer only when its stamp equals started's, the serving object's stamp as read at the
// attempt's start; any other stamp ends the attempt.
func DecideRightToAnswer(started GenerationBody, writeAck uint64, read KeyRead) RightToAnswer {
	value, ok := read.value()
	if !ok || read.Entry.UpTo < writeAck {
		return AnswerReadAgain
	}
	stamp, err := DecodeStamp(StampKey, value)
	if err != nil || started.State != GenerationServing || started.Stamp == nil || stamp.String() != *started.Stamp {
		return AnswerEndAttempt
	}
	return AnswerPermitted
}

// KeepServing is the decision of the object's minute read: serving goes on only while the object
// reads serving with every field of started, the body that the replica read at its start. Any
// changed field, the moving state, and a missing or unreadable object, err, end serving.
func KeepServing(started GenerationBody, read GenerationCopy, err error) bool {
	body := read.Body
	return err == nil && body.State == GenerationServing && body.State == started.State &&
		body.Generation == started.Generation && body.RecoveryID == started.RecoveryID &&
		samePointee(body.From, started.From) && samePointee(body.Stamp, started.Stamp)
}

func samePointee[T comparable](a, b *T) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}
