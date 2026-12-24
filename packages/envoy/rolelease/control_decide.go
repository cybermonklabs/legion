package rolelease

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// The refusals of the CONTROL decisions. Each leaves the records and keys as they were.
var (
	ErrControlUnavailable = errors.New("rolelease: the CONTROL start waits; its caller retries")
	ErrControlClosed      = errors.New("rolelease: a move closed the CONTROL record, so no start claim follows")
	ErrControlClaimed     = errors.New("rolelease: the CONTROL record's claim is taken or not yet due")
	ErrControlResult      = errors.New("rolelease: only the original started executor gives the one real result")
	ErrControlHead        = errors.New("rolelease: the role's CONTROL head is not in the state that the change takes")
	ErrDrainAnswer        = errors.New("rolelease: the drain answer does not count")
)

// ControlRequest is a CONTROL request as the role service admits it: its canonical command, the
// command's digest, the verified owner and scope, the role key and the original attempt id.
type ControlRequest struct {
	Command   string
	Digest    string
	Owner     SendingCaller
	Scope     []string
	Role      string
	AttemptID string
}

// ControlCommandDigest is the digest of a canonical CONTROL command: its SHA-256, lowercase hex.
func ControlCommandDigest(command string) string {
	sum := sha256.Sum256([]byte(command))
	return hex.EncodeToString(sum[:])
}

// AdmitControl persists a CONTROL request before its dispatch: the create-if-absent at key of its
// record, admitted, with the command, digest, owner, scope and original attempt.
func AdmitControl(key string, req ControlRequest) (ControlRecord, Batch, error) {
	record, err := controlOf(req)
	if err != nil {
		return ControlRecord{}, Batch{}, err
	}
	value, err := EncodeAdmissionRecord(key, AdmissionRecord{Control: &record})
	if err != nil {
		return ControlRecord{}, Batch{}, err
	}
	return record, NewBatch(LeaseBucket, []WriteKind{WriteNewAdmission}, CreateOp(key, value)), nil
}

// AdmitSupersedingControl is the fresh admission of a same-id CONTROL retry over a record that a move
// closed failed, never executed: the compare-and-set at that record's revision, so exactly one
// retry is admitted. It refuses every other record, and a request that the record does not bind.
func AdmitSupersedingControl(key string, closed Entry, req ControlRequest) (ControlRecord, Batch, error) {
	read, err := readAdmission(key, closed)
	if err != nil {
		return ControlRecord{}, Batch{}, err
	}
	if err := CheckControlRequest(read, req); err != nil {
		return ControlRecord{}, Batch{}, err
	}
	if read.Control.State != ControlNeverExecuted || read.Control.ClosedBy == "" {
		return ControlRecord{}, Batch{}, fmt.Errorf("%w: only a CONTROL closed failed, never executed by a move is superseded, not one in state %s", ErrRecordState, read.Control.State)
	}
	record, err := controlOf(req)
	if err != nil {
		return ControlRecord{}, Batch{}, err
	}
	op, err := controlOp(key, closed.Revision, record)
	if err != nil {
		return ControlRecord{}, Batch{}, err
	}
	return record, NewBatch(LeaseBucket, []WriteKind{WriteSupersedingAdmission}, op), nil
}

// CheckControlRequest refuses a CONTROL request under an id whose record binds another kind, owner,
// scope, role, command, digest or attempt, and a request whose digest is not its command's.
func CheckControlRequest(record AdmissionRecord, req ControlRequest) error {
	if record.Control == nil {
		return fmt.Errorf("%w: a CONTROL reuses the id of a SEND", ErrAdmissionReuse)
	}
	c := record.Control
	var field string
	switch {
	case req.Digest != ControlCommandDigest(req.Command):
		field = "digest of its command"
	case c.Owner != req.Owner:
		field = "owner"
	case !slices.Equal(c.Scope, req.Scope):
		field = "scope"
	case c.Role != req.Role:
		field = "role"
	case c.Command != req.Command:
		field = "command"
	case c.Digest != req.Digest:
		field = "digest"
	case c.AttemptID != req.AttemptID:
		field = "attempt"
	default:
		return nil
	}
	return fmt.Errorf("%w: the request changes the %s", ErrAdmissionReuse, field)
}

// ClaimControlDispatch is the dispatch claim at the record's revision read: it moves an admitted
// record to dispatched, so one claim permits one dispatch.
func ClaimControlDispatch(key string, read Entry, at time.Time) (ControlRecord, Batch, error) {
	record, err := readControl(key, read)
	if err != nil {
		return ControlRecord{}, Batch{}, err
	}
	if record.State != ControlAdmitted {
		return ControlRecord{}, Batch{}, fmt.Errorf("%w: the record is %s", ErrControlClaimed, record.State)
	}
	record.State, record.DispatchedAt = ControlDispatched, at
	batch, err := controlUpdate(key, read.Revision, record, WriteAdmissionTransition)
	return record, batch, err
}

// ClaimControlStart is the executor-start claim at the record's revision read: it moves a dispatched
// record to started with the verified identity of the executor that wins it, so one claim permits
// one legacy act. It refuses a start that states no executor instance, and a record that a move
// closed.
func ClaimControlStart(key string, read Entry, executor ExecutorIdentity, at time.Time) (ControlRecord, Batch, error) {
	record, op, err := startClaim(key, read, executor, at)
	if err != nil {
		return ControlRecord{}, Batch{}, err
	}
	return record, NewBatch(LeaseBucket, []WriteKind{WriteControlStart}, op), nil
}

func startClaim(key string, read Entry, executor ExecutorIdentity, at time.Time) (ControlRecord, KeyOp, error) {
	if executor.Process == "" {
		return ControlRecord{}, KeyOp{}, fmt.Errorf("%w: the start states no executor instance", ErrInvalidRequest)
	}
	record, err := readControl(key, read)
	if err != nil {
		return ControlRecord{}, KeyOp{}, err
	}
	switch {
	case record.ClosedBy != "" || record.State == ControlNeverExecuted:
		return ControlRecord{}, KeyOp{}, fmt.Errorf("%w: closed by %q in state %s", ErrControlClosed, record.ClosedBy, record.State)
	case record.State != ControlDispatched:
		return ControlRecord{}, KeyOp{}, fmt.Errorf("%w: the record is %s", ErrControlClaimed, record.State)
	}
	record.State, record.StartedBy, record.StartedAt = ControlStarted, &executor, at
	op, err := controlOp(key, read.Revision, record)
	return record, op, err
}

// RecordControlUncertain freezes a started record whose result was lost: effect_unknown, which never
// executes again and whose operation key stays.
func RecordControlUncertain(key string, read Entry) (ControlRecord, Batch, error) {
	record, err := readControl(key, read)
	if err != nil {
		return ControlRecord{}, Batch{}, err
	}
	if record.State != ControlStarted {
		return ControlRecord{}, Batch{}, fmt.Errorf("%w: the record is %s, not started", ErrRecordState, record.State)
	}
	record.State = ControlEffectUnknown
	batch, err := controlUpdate(key, read.Revision, record, WriteAdmissionTransition)
	return record, batch, err
}

// ControlStep is how a same-id CONTROL retry is answered from its record.
type ControlStep string

// Result replays the known real result unchanged; InFlight answers unavailable and executes nothing;
// EffectUnknown answers unavailable with effect-unknown wording and never executes again; Fresh
// admits the retry fresh over a record that a move closed failed, never executed.
const (
	ControlStepResult        ControlStep = "result"
	ControlStepInFlight      ControlStep = "in_flight"
	ControlStepEffectUnknown ControlStep = "effect_unknown"
	ControlStepFresh         ControlStep = "fresh"
)

// ControlReplay is a same-id CONTROL retry's answer from its record.
type ControlReplay struct {
	Step   ControlStep
	Result string
}

// ReplayControl answers a same-id CONTROL retry from its record. It never reads a later state to
// make up a result.
func ReplayControl(record ControlRecord) ControlReplay {
	switch record.State {
	case ControlDone:
		return ControlReplay{Step: ControlStepResult, Result: record.Result}
	case ControlEffectUnknown:
		return ControlReplay{Step: ControlStepEffectUnknown}
	case ControlNeverExecuted:
		return ControlReplay{Step: ControlStepFresh}
	}
	return ControlReplay{Step: ControlStepInFlight}
}

// LiveOperation is one operation key of a role as read, with whether its attempt has ended, which
// the role service learns from the executor connection that started it.
type LiveOperation struct {
	Key       string
	Revision  uint64
	Operation ControlOperation
	Ended     bool
}

// ControlClaim is a caller-visible CONTROL's admission record as read, and the time its claim
// records.
type ControlClaim struct {
	Key  string
	Read Entry
	At   time.Time
}

// ControlStart is the input of DecideControlStart: the role's head as read (nil when absent) at its
// revision (0 when absent), every operation key of the role, the cap N_ctl that the role service
// supplies, the new operation with its executor connection, the verified identity of the executor
// that asks for the start, and for a caller-visible CONTROL its admission record, whose start claim
// records that identity.
type ControlStart struct {
	Generation   uint64
	Role         string
	Head         *ControlHead
	HeadRevision uint64
	Operations   []LiveOperation
	NCtl         uint64
	Operation    ControlOperation
	Identity     ExecutorIdentity
	Claim        *ControlClaim
}

// DecideControlStart is the start of a legacy CONTROL operation: one batch with the head
// compare-and-set that raises open, the create of the operation key, and a caller-visible
// CONTROL's executor-start claim. It answers ErrControlUnavailable while the head is closed, while
// a live clearing reset holds the reserved place, and while the role holds N_ctl keys other than a
// clearing reset's. A clearing reset starts in the place reserved beyond N_ctl only when the head is
// open and every other key's attempt has ended, and deletes an ended clearing reset's key in its
// batch.
func DecideControlStart(s ControlStart) (Batch, error) {
	head := ControlHead{}
	if s.Head != nil {
		head = *s.Head
	}
	if head.Closed != "" {
		return Batch{}, fmt.Errorf("%w: a move holds the role's head", ErrControlUnavailable)
	}
	var resets, liveResets, liveOthers uint64
	var endedResets []LiveOperation
	for _, op := range s.Operations {
		switch {
		case op.Operation.Kind != ControlOperationClearingReset:
			if !op.Ended {
				liveOthers++
			}
		case op.Ended:
			resets++
			endedResets = append(endedResets, op)
		default:
			resets++
			liveResets++
		}
	}
	if liveResets > 0 {
		return Batch{}, fmt.Errorf("%w: a live clearing reset holds the reserved place", ErrControlUnavailable)
	}
	var ops []KeyOp
	if s.Operation.Kind == ControlOperationClearingReset {
		switch {
		case liveOthers > 0:
			return Batch{}, fmt.Errorf("%w: %d other keys' attempts are live", ErrControlUnavailable, liveOthers)
		case head.Open < uint64(len(endedResets)):
			return Batch{}, fmt.Errorf("%w: open %d is below the ended clearing resets' %d keys", ErrControlHead, head.Open, len(endedResets))
		}
		for _, op := range endedResets {
			ops = append(ops, DeleteOp(op.Key, op.Revision))
		}
		head.Open -= uint64(len(endedResets))
	} else if head.Open < resets || head.Open-resets >= s.NCtl || uint64(len(s.Operations))-resets >= s.NCtl {
		return Batch{}, fmt.Errorf("%w: the role holds N_ctl=%d operations", ErrControlUnavailable, s.NCtl)
	}
	head.Open++
	headOp, err := controlHeadOp(s.Generation, s.Role, head, s.Head == nil, s.HeadRevision)
	if err != nil {
		return Batch{}, err
	}
	opKey, err := FormatKey(KeyInfo{Kind: KindControlOperation, Generation: s.Generation, Role: s.Role, OperationID: s.Operation.ID})
	if err != nil {
		return Batch{}, err
	}
	value, err := EncodeControlOperation(opKey, s.Operation)
	if err != nil {
		return Batch{}, err
	}
	ops = append([]KeyOp{headOp, CreateOp(opKey, value)}, ops...)
	if s.Operation.Kind == ControlOperationCaller {
		claim, err := controlClaimOp(s.Claim, s.Operation, s.Identity)
		if err != nil {
			return Batch{}, err
		}
		ops = append(ops, claim)
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteControlStart}, ops...), nil
}

func controlClaimOp(claim *ControlClaim, operation ControlOperation, executor ExecutorIdentity) (KeyOp, error) {
	if claim == nil {
		return KeyOp{}, fmt.Errorf("%w: a caller-visible CONTROL starts with its admission record", ErrControlClaimed)
	}
	info, err := keyOf(KindAdmission, claim.Key)
	if err != nil {
		return KeyOp{}, err
	}
	if info.IDHash != operation.ID {
		return KeyOp{}, fmt.Errorf("%w: operation %s names another record than %s", ErrControlClaimed, operation.ID, claim.Key)
	}
	_, op, err := startClaim(claim.Key, claim.Read, executor, claim.At)
	return op, err
}

// ControlResultInput is the input of DecideControlResult: the role's head as read, the operation's
// key as read (nil when a reset, a drain or a generation change already removed it), a
// caller-visible CONTROL's admission record, which after a generation change is the new
// generation's copy, and the answer's executor connection, the identity of its executor with the
// instance id that the answer states, the attempt it answers and its result.
type ControlResultInput struct {
	Generation   uint64
	Role         string
	Head         ControlHead
	HeadRevision uint64
	Operation    *LiveOperation
	Claim        *ControlClaim
	Executor     string
	Identity     ExecutorIdentity
	AttemptID    string
	Result       string
}

// DecideControlResult is a real result's batch: the delete of the operation key with the head
// compare-and-set that lowers open, and a caller-visible CONTROL's record moved to done. Only the
// connection that started the operation deletes its key, and the record takes the result only when
// the answer names the record's attempt and comes from the executor instance that won its start
// claim, with its verified kind and identity, also after the key is gone and over a move's
// effect-unknown close. A record that already holds its result answers it again with no write
// (nil), and refuses another one.
func DecideControlResult(in ControlResultInput) (*Batch, error) {
	var ops []KeyOp
	if in.Claim != nil {
		record, err := readControl(in.Claim.Key, in.Claim.Read)
		if err != nil {
			return nil, err
		}
		switch {
		case record.StartedBy == nil || *record.StartedBy != in.Identity || record.AttemptID != in.AttemptID:
			return nil, fmt.Errorf("%w: executor %+v answering attempt %q did not win the start claim of attempt %q", ErrControlResult, in.Identity, in.AttemptID, record.AttemptID)
		case record.State == ControlDone && record.Result == in.Result:
			return nil, nil
		case record.State == ControlDone:
			return nil, fmt.Errorf("%w: the record already holds its result", ErrControlResult)
		case record.State != ControlStarted && record.State != ControlEffectUnknown:
			return nil, fmt.Errorf("%w: the record is %s", ErrRecordState, record.State)
		}
		record.State, record.Result = ControlDone, in.Result
		op, err := controlOp(in.Claim.Key, in.Claim.Read.Revision, record)
		if err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	if in.Operation != nil {
		if in.Operation.Operation.Executor != in.Executor {
			return nil, fmt.Errorf("%w: executor %q did not start %s", ErrControlResult, in.Executor, in.Operation.Key)
		}
		lowered, err := lowerOpen(in.Generation, in.Role, in.Head, in.HeadRevision, []LiveOperation{*in.Operation})
		if err != nil {
			return nil, err
		}
		ops = append(ops, lowered...)
	}
	if len(ops) == 0 {
		return nil, fmt.Errorf("%w: the result names no operation key and no record", ErrRecordState)
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteControlResult}, ops...)
	return &batch, nil
}

// DecideClearingResetAnswer is a clearing reset's answer: the delete of the ended keys it cleared,
// with the head compare-and-set that lowers open by their number.
func DecideClearingResetAnswer(generation uint64, role string, head ControlHead, headRevision uint64, cleared []LiveOperation) (Batch, error) {
	for _, op := range cleared {
		if !op.Ended || op.Operation.Kind == ControlOperationClearingReset {
			return Batch{}, fmt.Errorf("%w: %s is not an ended key that a clearing reset clears", ErrRecordState, op.Key)
		}
	}
	ops, err := lowerOpen(generation, role, head, headRevision, cleared)
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteControlResult}, ops...), nil
}

// PrepareControlHead is the head that a move's prepare writes over head (nil when absent): closed
// holds the move's activation id, and open and reopened_at stay. It refuses a head that a move
// already closed.
func PrepareControlHead(head *ControlHead, activationID string) (ControlHead, error) {
	if !isLowerHex(activationID, 32) {
		return ControlHead{}, fmt.Errorf("%w: %q is no activation id", ErrControlHead, activationID)
	}
	var next ControlHead
	if head != nil {
		next = *head
	}
	if next.Closed != "" {
		return ControlHead{}, fmt.Errorf("%w: %w: activation %s holds the head", ErrControlHead, ErrConflictingPreparation, next.Closed)
	}
	next.Closed = activationID
	return next, nil
}

// AbortControlHead is the head that a move's abort at time at writes: closed is cleared and
// reopened_at set, and open, with every operation key, stays. It refuses a head that another
// activation id closed.
func AbortControlHead(head ControlHead, activationID string, at time.Time) (ControlHead, error) {
	if head.Closed != activationID {
		return ControlHead{}, fmt.Errorf("%w: %w: activation %q, not %q, holds the head", ErrControlHead, ErrActivationMismatch, head.Closed, activationID)
	}
	head.Closed, head.ReopenedAt = "", at
	return head, nil
}

// DrainAnswer is one answer of the drain's read: the number of replies it came in, and its
// last-per-subject listing of the role's head and operation keys.
type DrainAnswer struct {
	Replies int
	Listing Listing
}

// DrainState is the drain decided from one answer: complete when every operation key is gone by a
// real result or is effect-unknown with its attempt ended, and those remaining keys.
type DrainState struct {
	Complete  bool
	Remaining []LiveOperation
}

// DecideDrain decides a move's drain of the role's operations from one answer. Only a complete
// answer in one reply that holds the head, closed by this activation, at or above the prepare's
// acknowledged sequence counts. A delete marker is not a key; a key whose attempt has not ended, by
// ended, keeps the drain open.
func DecideDrain(generation uint64, role, activationID string, prepareAck uint64, answer DrainAnswer, ended map[string]bool) (DrainState, error) {
	headKey, err := FormatKey(KeyInfo{Kind: KindControlHead, Generation: generation, Role: role})
	if err != nil {
		return DrainState{}, err
	}
	if answer.Replies != 1 {
		return DrainState{}, fmt.Errorf("%w: it came in %d replies", ErrDrainAnswer, answer.Replies)
	}
	var head *Entry
	var keys []Entry
	for _, e := range answer.Listing.Entries {
		switch {
		case e.Key == headKey && !e.Deleted:
			head = &e
		case strings.HasPrefix(e.Key, headKey+".") && !e.Deleted:
			keys = append(keys, e)
		}
	}
	if head == nil {
		return DrainState{}, fmt.Errorf("%w: it holds no head", ErrDrainAnswer)
	}
	decoded, err := DecodeControlHead(headKey, head.Value)
	if err != nil {
		return DrainState{}, err
	}
	switch {
	case head.Revision < prepareAck:
		return DrainState{}, fmt.Errorf("%w: its head at %d predates the prepare at %d", ErrDrainAnswer, head.Revision, prepareAck)
	case decoded.Closed != activationID:
		return DrainState{}, fmt.Errorf("%w: its head is closed by %q", ErrDrainAnswer, decoded.Closed)
	}
	state := DrainState{Complete: true}
	for _, e := range keys {
		operation, err := DecodeControlOperation(e.Key, e.Value)
		if err != nil {
			return DrainState{}, err
		}
		if !ended[e.Key] {
			state.Complete = false
			continue
		}
		state.Remaining = append(state.Remaining, LiveOperation{Key: e.Key, Revision: e.Revision, Operation: operation, Ended: true})
	}
	if !state.Complete {
		state.Remaining = nil
	}
	return state, nil
}

// DrainDelete is the batch after the claim reset's answer that deletes the drain's remaining
// effect-unknown keys and lowers open by their number.
func DrainDelete(generation uint64, role string, head ControlHead, headRevision uint64, remaining []LiveOperation) (Batch, error) {
	ops, err := lowerOpen(generation, role, head, headRevision, remaining)
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteDrainDelete}, ops...), nil
}

func lowerOpen(generation uint64, role string, head ControlHead, headRevision uint64, deleted []LiveOperation) ([]KeyOp, error) {
	if head.Open < uint64(len(deleted)) {
		return nil, fmt.Errorf("%w: open %d is below the %d keys deleted", ErrControlHead, head.Open, len(deleted))
	}
	head.Open -= uint64(len(deleted))
	headOp, err := controlHeadOp(generation, role, head, false, headRevision)
	if err != nil {
		return nil, err
	}
	ops := []KeyOp{headOp}
	for _, op := range deleted {
		ops = append(ops, DeleteOp(op.Key, op.Revision))
	}
	return ops, nil
}

func controlHeadOp(generation uint64, role string, head ControlHead, absent bool, revision uint64) (KeyOp, error) {
	key, err := FormatKey(KeyInfo{Kind: KindControlHead, Generation: generation, Role: role})
	if err != nil {
		return KeyOp{}, err
	}
	value, err := EncodeControlHead(key, head)
	if err != nil {
		return KeyOp{}, err
	}
	if absent {
		return CreateOp(key, value), nil
	}
	return UpdateOp(key, value, revision), nil
}

func controlOf(req ControlRequest) (ControlRecord, error) {
	if req.Digest != ControlCommandDigest(req.Command) {
		return ControlRecord{}, fmt.Errorf("%w: the digest is not its command's", ErrAdmissionReuse)
	}
	return ControlRecord{State: ControlAdmitted, Command: req.Command, Digest: req.Digest, Owner: req.Owner, Scope: slices.Clone(req.Scope), Role: req.Role, AttemptID: req.AttemptID}, nil
}

func readControl(key string, read Entry) (ControlRecord, error) {
	record, err := readAdmission(key, read)
	if err != nil {
		return ControlRecord{}, err
	}
	if record.Control == nil {
		return ControlRecord{}, fmt.Errorf("%w: %s holds a SEND record", ErrAdmissionReuse, key)
	}
	return *record.Control, nil
}

func controlUpdate(key string, revision uint64, record ControlRecord, kinds ...WriteKind) (Batch, error) {
	op, err := controlOp(key, revision, record)
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, kinds, op), nil
}

func controlOp(key string, revision uint64, record ControlRecord) (KeyOp, error) {
	value, err := EncodeAdmissionRecord(key, AdmissionRecord{Control: &record})
	if err != nil {
		return KeyOp{}, err
	}
	return UpdateOp(key, value, revision), nil
}
