package rolelease

import (
	"errors"
	"fmt"
	"time"
)

// The refusals of the forward decisions. Each leaves fwd.<generation> as it was.
var (
	ErrForwardUnread  = errors.New("rolelease: the decision needs the leader read of fwd.<generation>")
	ErrSwitchRefused  = errors.New("rolelease: the forward record cannot switch yet")
	ErrForwardCounted = errors.New("rolelease: the outstanding legacy-form count does not hold the action")
)

// ForwardRead is a leader read of fwd.<generation>: its record and the revision a write conditions
// on.
type ForwardRead struct {
	Record   ForwardRecord
	Revision uint64
}

// ReadForward strictly decodes a leader read of the forward record at key.
func ReadForward(key string, read Entry) (ForwardRead, error) {
	if read.Deleted {
		return ForwardRead{}, fmt.Errorf("%w: %s holds a delete marker", ErrForwardUnread, key)
	}
	record, err := DecodeForwardRecord(key, read.Value)
	if err != nil {
		return ForwardRead{}, err
	}
	return ForwardRead{Record: record, Revision: read.Revision}, nil
}

// StartForward is the forward decision of a serving attempt's start of generation at startedAt:
// the first attempt, which finds no record, creates fwd.<generation> with that start as its barrier
// and no outstanding action; an attempt that finds the record writes nothing. The creation is
// outside the registry of write kinds: a refused one ends its serving attempt, and the next attempt
// creates the record again.
func StartForward(generation uint64, startedAt time.Time, existing *ForwardRead) (*Batch, error) {
	if existing != nil {
		return nil, nil
	}
	batch, err := forwardCreate(WriteForwardStart, ForwardRecord{Generation: generation, Barrier: startedAt})
	return &batch, err
}

// ForwardRebuild is the input of RebuildForward: the generation a move copies into, the source
// generation's record (nil when the move found none), the count of copied non-terminal legacy-form
// actions, whether the move is a recovery that can lose acknowledged lease writes, and the
// recovery's start.
type ForwardRebuild struct {
	Generation    uint64
	Source        *ForwardRecord
	Outstanding   uint64
	Lossy         bool
	RecoveryStart time.Time
}

// RebuildForward is the forward record that a move into a generation creates, one of the move's
// generation copies. Its count is the copied non-terminal legacy-form actions, never the source's
// stored count. A surviving switched state stays with its evidence; a lossy recovery moves an
// unswitched barrier to its start at the least; a missing record starts at the recovery's start.
func RebuildForward(r ForwardRebuild) (ForwardRecord, Batch, error) {
	record := ForwardRecord{Generation: r.Generation, Barrier: r.RecoveryStart, Outstanding: r.Outstanding}
	if s := r.Source; s != nil {
		record.Barrier, record.Evidence, record.SwitchedAt = s.Barrier, s.Evidence, s.SwitchedAt
		if r.Lossy && !s.Switched() && s.Barrier.Before(r.RecoveryStart) {
			record.Barrier = r.RecoveryStart
		}
	}
	batch, err := forwardCreate(WriteGenerationCopy, record)
	return record, batch, err
}

// SwitchForward is the switch compare-and-set of a forward record at now: only with no outstanding
// legacy-form action, the deploy-record evidence, and ForwardSwitchWait since the barrier.
func SwitchForward(read ForwardRead, now time.Time, evidence string) (Batch, error) {
	r := read.Record
	switch {
	case r.Switched():
		return Batch{}, fmt.Errorf("%w: it switched at %s", ErrSwitchRefused, formatFixedTime(r.SwitchedAt))
	case r.Outstanding != 0:
		return Batch{}, fmt.Errorf("%w: %d legacy-form actions are outstanding", ErrSwitchRefused, r.Outstanding)
	case evidence == "":
		return Batch{}, fmt.Errorf("%w: no deploy-record evidence", ErrSwitchRefused)
	case now.Before(r.Barrier.Add(ForwardSwitchWait)):
		return Batch{}, fmt.Errorf("%w: %s is before 72 hours after the barrier", ErrSwitchRefused, formatFixedTime(now))
	}
	r.Evidence, r.SwitchedAt = evidence, now
	op, err := forwardOp(r, read.Revision)
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteForwardTransition}, op), nil
}

func forwardCreate(kind WriteKind, record ForwardRecord) (Batch, error) {
	key, err := FormatKey(KeyInfo{Kind: KindForward, Generation: record.Generation})
	if err != nil {
		return Batch{}, err
	}
	value, err := EncodeForwardRecord(key, record)
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{kind}, CreateOp(key, value)), nil
}

func forwardOp(record ForwardRecord, revision uint64) (KeyOp, error) {
	key, err := FormatKey(KeyInfo{Kind: KindForward, Generation: record.Generation})
	if err != nil {
		return KeyOp{}, err
	}
	value, err := EncodeForwardRecord(key, record)
	if err != nil {
		return KeyOp{}, err
	}
	return UpdateOp(key, value, revision), nil
}

func forwardTerminal(key string, before SendRecord, forward *ForwardRead, duplicateAt *time.Time) (*KeyOp, error) {
	if before.Action == nil || before.Action.Kind != ActionForward || before.Action.IDForm != ForwardIDLegacy || !openAction(before) {
		return nil, nil
	}
	if forward == nil {
		return nil, ErrForwardUnread
	}
	info, err := keyOf(KindAdmission, key)
	if err != nil {
		return nil, err
	}
	next := forward.Record
	switch {
	case next.Generation != info.Generation:
		return nil, fmt.Errorf("%w: fwd.%d for a record of generation %d", ErrForwardUnread, next.Generation, info.Generation)
	case next.Outstanding == 0:
		return nil, fmt.Errorf("%w: the count is 0", ErrForwardCounted)
	}
	next.Outstanding--
	if duplicateAt != nil && duplicateAt.After(next.Barrier) {
		next.Barrier = *duplicateAt
	}
	op, err := forwardOp(next, forward.Revision)
	return &op, err
}
