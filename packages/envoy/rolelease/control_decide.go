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
	ErrControlResult      = errors.New("rolelease: the CONTROL record already holds another real result")
	ErrControlHead        = errors.New("rolelease: the role's CONTROL head is not in the state that the change takes")
	ErrDrainAnswer        = errors.New("rolelease: the drain answer does not count")
)

// ControlRequest is a CONTROL request as the role service admits it: its CONTROL id, whose
// ControlKeyHash names the record's key and a caller-visible operation's <id>, its canonical
// command, the command's digest, the verified owner and scope, the role key and the original
// attempt id.
type ControlRequest struct {
	ID        string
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

// RecordControlUncertain marks a started record whose result was lost effect_unknown. The record was
// frozen by its won start claim already, so the mark changes no answer, and its operation key stays.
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

// Result replays the known real result unchanged; InFlight answers unavailable for a record with no
// won start claim and executes nothing; EffectUnknown answers unavailable with effect-unknown wording
// for a won start claim with no result, marked or not, and never executes again; Fresh admits the
// retry fresh over a record that a move closed failed, never executed.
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
	case ControlStarted, ControlEffectUnknown:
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

// MaxControlOpen is the highest N_ctl. The server answers the drain's one request with at most 1,024
// messages, which must hold the head, every counted operation, the reserved clearing reset and the
// delete markers that their collector has not purged yet.
const MaxControlOpen = 1000

// ControlStart is the input of DecideControlStart: the role's head as read (nil when absent) at its
// revision (0 when absent), every operation key of the role in one listing with OperationsUpTo, the
// stream sequence that the listing reflects, the cap N_ctl that the role service supplies, the new
// operation with its executor connection (a clearing reset names in Clears the counted ended key that
// it clears), the VerifiedCaller that the start request's connection authenticated as, the instance id
// that the request states, and for a caller-visible CONTROL its admission record of the same role and
// generation, whose start claim records the caller's kind, identity and session with the stated
// instance id as its process.
type ControlStart struct {
	Generation     uint64
	Role           string
	Head           *ControlHead
	HeadRevision   uint64
	Operations     []LiveOperation
	OperationsUpTo uint64
	NCtl           uint64
	Operation      ControlOperation
	Caller         VerifiedCaller
	Instance       string
	Claim          *ControlClaim
}

// DecideControlStart is the start of a legacy CONTROL operation: one batch with the head
// compare-and-set, the create of the operation key, and a caller-visible CONTROL's executor-start
// claim, which moves its dispatched record to started, so one claim permits one legacy act. It refuses
// a caller-visible start that states no instance id before any effect, and one whose record a move
// closed. It answers ErrControlUnavailable while the head is closed and while Clearing names a
// clearing reset that Operations does not list with its attempt ended. Any other operation than a
// clearing reset answers ErrControlUnavailable while Open is at N_ctl, and its start raises Open. A
// clearing reset takes the one place reserved beyond N_ctl, only while every other key's attempt has
// ended and for a counted ended key, which its Clears names: its start writes its id into Clearing,
// leaves Open as it is, and deletes the key of an ended clearing reset, whose place it takes. It
// answers ErrControlUnavailable over a listing older than the head, or one that holds another number
// of keys than Open counts, since such a listing can omit a live key.
func DecideControlStart(s ControlStart) (Batch, error) {
	if s.Operation.Kind == ControlOperationCaller && s.Instance == "" {
		return Batch{}, fmt.Errorf("%w: the start states no executor instance", ErrInvalidRequest)
	}
	if s.NCtl > MaxControlOpen {
		return Batch{}, fmt.Errorf("%w: N_ctl %d is above %d", ErrInvalidRequest, s.NCtl, MaxControlOpen)
	}
	head := ControlHead{}
	if s.Head != nil {
		head = *s.Head
	}
	if head.Closed != "" {
		return Batch{}, fmt.Errorf("%w: a move holds the role's head", ErrControlUnavailable)
	}
	if head.Clearing != "" && !slices.ContainsFunc(s.Operations, func(op LiveOperation) bool { return op.Operation.ID == head.Clearing && op.Ended }) {
		return Batch{}, fmt.Errorf("%w: clearing reset %s holds the reserved place, and no listed key shows its attempt ended", ErrControlUnavailable, head.Clearing)
	}
	var ops []KeyOp
	if s.Operation.Kind == ControlOperationClearingReset {
		taken, err := clearingResetStart(s, head.Open)
		if err != nil {
			return Batch{}, err
		}
		ops = taken
		head.Clearing = s.Operation.ID
	} else {
		if head.Open >= s.NCtl {
			return Batch{}, fmt.Errorf("%w: open %d is at N_ctl=%d", ErrControlUnavailable, head.Open, s.NCtl)
		}
		head.Open++
	}
	raised, err := headOp(s.Generation, s.Role, head, HeadRead{Revision: s.HeadRevision, Found: s.Head != nil})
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
	ops = append([]KeyOp{raised, CreateOp(opKey, value)}, ops...)
	if s.Operation.Kind == ControlOperationCaller {
		claim, err := startClaimOp(s)
		if err != nil {
			return Batch{}, err
		}
		ops = append(ops, claim)
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteControlStart}, ops...), nil
}

func clearingResetStart(s ControlStart, open uint64) ([]KeyOp, error) {
	if s.OperationsUpTo < s.HeadRevision {
		return nil, fmt.Errorf("%w: the operation keys were listed at %d, before the head's revision %d", ErrControlUnavailable, s.OperationsUpTo, s.HeadRevision)
	}
	var ops []KeyOp
	var counted uint64
	clears := false
	for _, op := range s.Operations {
		switch {
		case !op.Ended:
			return nil, fmt.Errorf("%w: the attempt of %s has not ended", ErrControlUnavailable, op.Key)
		case op.Operation.Kind == ControlOperationClearingReset:
			ops = append(ops, DeleteOp(op.Key, op.Revision))
		default:
			counted++
			clears = clears || op.Operation.ID == s.Operation.Clears
		}
	}
	if counted != open {
		return nil, fmt.Errorf("%w: the listing holds %d of the %d keys that open counts", ErrControlUnavailable, counted, open)
	}
	if !clears {
		return nil, fmt.Errorf("%w: clears %q names no counted ended operation key of the role", ErrInvalidRequest, s.Operation.Clears)
	}
	return ops, nil
}

func startClaimOp(s ControlStart) (KeyOp, error) {
	if s.Claim == nil {
		return KeyOp{}, fmt.Errorf("%w: a caller-visible CONTROL starts with its admission record", ErrControlClaimed)
	}
	record, err := operationRecord(*s.Claim, s.Generation, s.Role, s.Operation.ID)
	if err != nil {
		return KeyOp{}, err
	}
	switch {
	case record.ClosedBy != "" || record.State == ControlNeverExecuted:
		return KeyOp{}, fmt.Errorf("%w: closed by %q in state %s", ErrControlClosed, record.ClosedBy, record.State)
	case record.State != ControlDispatched:
		return KeyOp{}, fmt.Errorf("%w: the record is %s", ErrControlClaimed, record.State)
	}
	record.State, record.StartedAt = ControlStarted, s.Claim.At
	record.StartedBy = &ExecutorIdentity{Kind: s.Caller.Kind, Identity: s.Caller.Identity, Session: s.Caller.Session, Process: s.Instance}
	return controlOp(s.Claim.Key, s.Claim.Read.Revision, record)
}

func operationRecord(claim ControlClaim, generation uint64, role, operationID string) (ControlRecord, error) {
	info, err := keyOf(KindAdmission, claim.Key)
	if err != nil {
		return ControlRecord{}, err
	}
	record, err := readControl(claim.Key, claim.Read)
	if err != nil {
		return ControlRecord{}, err
	}
	if info.Generation != generation || info.IDHash != operationID || record.Role != role {
		return ControlRecord{}, fmt.Errorf("%w: operation %s of role %s in generation %d names another record than %s of role %s", ErrControlClaimed, operationID, role, generation, claim.Key, record.Role)
	}
	return record, nil
}

// ControlAttempt is the attempt that a CONTROL result carries: the original attempt id and the
// identity of the executor that won its start claim, as the admission record keeps them.
type ControlAttempt struct {
	ID       string
	Executor ExecutorIdentity
}

// OperationRead is one read of an operation key as the result decision takes it: its key and, with
// Found, the operation that it holds at Revision. Without Found the key holds none only where Absent
// reports a delete marker or the leader's check of a reading of absence; a bare "not found" answer is
// no absence.
type OperationRead struct {
	Key       string
	Revision  uint64
	Operation ControlOperation
	Found     bool
	Absent    bool
}

func (r OperationRead) id(generation uint64, role string) (string, error) {
	info, err := keyOf(KindControlOperation, r.Key)
	switch {
	case err != nil:
		return "", err
	case info.Generation != generation || info.Role != role || r.Found && r.Operation.ID != info.OperationID:
		return "", fmt.Errorf("%w: the read of %s is of no operation of role %s in generation %d", ErrInvalidRequest, r.Key, role, generation)
	case !r.Found && !r.Absent:
		return "", fmt.Errorf("%w: %s", ErrAbsenceUnconfirmed, r.Key)
	}
	return info.OperationID, nil
}

// ControlResultInput is the input of DecideControlResult: the role's head as read at its revision
// (zero when absent); the read of the operation's key, which a clearing reset, a takeover, the drain
// or a generation change can have left absent; for a clearing reset, the read of the key that its
// Clears names; a caller-visible CONTROL's admission record, which after a generation change is the new
// generation's copy; and the result's request: the executor connection that it came on, the
// VerifiedCaller that the connection authenticated as, the instance id that it states, the attempt
// that it carries, and its result.
type ControlResultInput struct {
	Generation   uint64
	Role         string
	Head         ControlHead
	HeadRevision uint64
	Operation    OperationRead
	Cleared      OperationRead
	Claim        *ControlClaim
	Executor     string
	Caller       VerifiedCaller
	Instance     string
	Attempt      ControlAttempt
	Result       string
}

// ControlResultDecision is DecideControlResult's answer: the batch to write, nil when the result
// writes nothing, and Stale when the result writes no ctl key and no head.
type ControlResultDecision struct {
	Batch *Batch
	Stale bool
}

// DecideControlResult decides a real result of a CONTROL operation. A caller-visible CONTROL's
// record takes the result only when the result carries the attempt that the record keeps, its
// request's verified kind and identity are the recorded ones, and the instance id that it states is
// the recorded process, on whatever connection it comes; any other result writes nothing and is stale.
// A maintenance operation or a clearing reset has no record, so its result counts only on the
// connection that started it. The ctl part writes only while the operation's key exists and, for a
// clearing reset, Clearing names the reset: in one batch with the record, the operation's key is
// deleted with the head compare-and-set, which lowers Open, or for a clearing reset clears Clearing,
// leaves Open as it is for the reset's own key, and deletes the counted key that its Clears names,
// lowering Open by one, only while that key exists. Otherwise the result is stale, and the
// caller-visible record that it meets still takes the result alone while the record holds the frozen
// uncertain state, a won start claim with no result. A record that already holds the result answers it
// again with no write, and refuses another one. A read that proves neither a key nor its absence is
// refused with ErrAbsenceUnconfirmed, so no result leaves a key counted behind it.
func DecideControlResult(in ControlResultInput) (ControlResultDecision, error) {
	id, err := in.Operation.id(in.Generation, in.Role)
	if err != nil {
		return ControlResultDecision{}, err
	}
	visible := len(id) == 64
	switch {
	case visible && in.Claim == nil:
		return ControlResultDecision{}, fmt.Errorf("%w: a caller-visible operation's result goes only with its admission record's claim test", ErrInvalidRequest)
	case !visible && in.Claim != nil:
		return ControlResultDecision{}, fmt.Errorf("%w: operation %s has no admission record", ErrInvalidRequest, id)
	case !visible && in.Operation.Operation.Executor != in.Executor:
		return ControlResultDecision{Stale: true}, nil
	}
	var ops []KeyOp
	if visible {
		record, err := operationRecord(*in.Claim, in.Generation, in.Role, id)
		if err != nil {
			return ControlResultDecision{}, err
		}
		if !wonStartClaim(record, in) {
			return ControlResultDecision{Stale: true}, nil
		}
		switch record.State {
		case ControlDone:
			if record.Result == in.Result {
				return ControlResultDecision{}, nil
			}
			return ControlResultDecision{}, fmt.Errorf("%w: the record holds %q", ErrControlResult, record.Result)
		case ControlStarted, ControlEffectUnknown:
		default:
			return ControlResultDecision{}, fmt.Errorf("%w: the record is %s", ErrRecordState, record.State)
		}
		record.State, record.Result = ControlDone, in.Result
		op, err := controlOp(in.Claim.Key, in.Claim.Read.Revision, record)
		if err != nil {
			return ControlResultDecision{}, err
		}
		ops = append(ops, op)
	}
	ctl, err := resultControlOps(in)
	if err != nil {
		return ControlResultDecision{}, err
	}
	decision := ControlResultDecision{Stale: ctl == nil}
	if ops = append(ops, ctl...); len(ops) > 0 {
		batch := NewBatch(LeaseBucket, []WriteKind{WriteControlResult}, ops...)
		decision.Batch = &batch
	}
	return decision, nil
}

func wonStartClaim(record ControlRecord, in ControlResultInput) bool {
	winner := record.StartedBy
	return winner != nil && in.Attempt.ID == record.AttemptID && in.Attempt.Executor == *winner &&
		in.Caller.Kind == winner.Kind && in.Caller.Identity == winner.Identity && in.Instance == winner.Process
}

func resultControlOps(in ControlResultInput) ([]KeyOp, error) {
	own, head := in.Operation, in.Head
	if !own.Found {
		return nil, nil
	}
	ops := []KeyOp{DeleteOp(own.Key, own.Revision)}
	switch {
	case own.Operation.Kind != ControlOperationClearingReset:
		if in.Cleared != (OperationRead{}) {
			return nil, fmt.Errorf("%w: a %s operation clears no key", ErrInvalidRequest, own.Operation.Kind)
		}
		if head.Open == 0 {
			return nil, fmt.Errorf("%w: open is 0 beside %s", ErrControlHead, own.Key)
		}
		head.Open--
	case head.Clearing != own.Operation.ID:
		return nil, nil
	default:
		counted, err := in.Cleared.id(in.Generation, in.Role)
		if err != nil {
			return nil, err
		}
		if counted != own.Operation.Clears {
			return nil, fmt.Errorf("%w: %s is not the key of %s, which the reset clears", ErrInvalidRequest, in.Cleared.Key, own.Operation.Clears)
		}
		head.Clearing = ""
		if in.Cleared.Found {
			switch {
			case in.Cleared.Operation.Kind == ControlOperationClearingReset:
				return nil, fmt.Errorf("%w: %s is a clearing reset's key, which open does not count", ErrInvalidRequest, in.Cleared.Key)
			case head.Open == 0:
				return nil, fmt.Errorf("%w: open is 0 beside %s", ErrControlHead, in.Cleared.Key)
			}
			head.Open--
			ops = append(ops, DeleteOp(in.Cleared.Key, in.Cleared.Revision))
		}
	}
	lowered, err := headOp(in.Generation, in.Role, head, HeadRead{Revision: in.HeadRevision, Found: true})
	if err != nil {
		return nil, err
	}
	return append([]KeyOp{lowered}, ops...), nil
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

// DrainMessage is one message of the drain's answer: the last version of one key, and the sequence
// that the server names in it as the answer's message before it, 0 for the first.
type DrainMessage struct {
	Entry    Entry
	Previous uint64
}

// DrainEnd is the server's own end of an answer: how many messages it held back, and the sequence of
// the last one that it sent.
type DrainEnd struct {
	Pending uint64
	Last    uint64
}

// DrainAnswer is the server's answer to the drain's one request, which it reads as one snapshot: its
// messages as received, delete markers included. End is nil where the server sent an error or no end.
// The server starts each request's chain at 0, so the joined answers of two requests are no answer.
type DrainAnswer struct {
	Messages []DrainMessage
	End      *DrainEnd
}

func (a DrainAnswer) whole() error {
	if a.End == nil {
		return fmt.Errorf("%w: the server did not end it", ErrDrainAnswer)
	}
	var last uint64
	for _, m := range a.Messages {
		if m.Previous != last || m.Entry.Revision <= last {
			return fmt.Errorf("%w: the message at %d names %d as the one before it, and %d came before it", ErrDrainAnswer, m.Entry.Revision, m.Previous, last)
		}
		last = m.Entry.Revision
	}
	if a.End.Pending != 0 || a.End.Last != last {
		return fmt.Errorf("%w: its end names %d pending and the last sequence %d, after the message at %d", ErrDrainAnswer, a.End.Pending, a.End.Last, last)
	}
	return nil
}

// DrainState is the drain decided from one answer: complete when every operation key is gone by a
// real result or is effect-unknown with its attempt ended, and those remaining keys.
type DrainState struct {
	Complete  bool
	Remaining []LiveOperation
}

// DecideDrain decides a move's drain of the role's operations from one answer. Only a whole answer
// counts, an unbroken chain up to the server's end with nothing pending, that holds the head, closed
// by this activation, at or above the prepare's acknowledged sequence. A delete marker is not a key.
// A key whose attempt has not ended, by ended, keeps the drain open.
func DecideDrain(generation uint64, role, activationID string, prepareAck uint64, answer DrainAnswer, ended map[string]bool) (DrainState, error) {
	headKey, err := FormatKey(KeyInfo{Kind: KindControlHead, Generation: generation, Role: role})
	if err != nil {
		return DrainState{}, err
	}
	if err := answer.whole(); err != nil {
		return DrainState{}, err
	}
	var head *Entry
	var keys []Entry
	for _, m := range answer.Messages {
		switch e := m.Entry; {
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
// effect-unknown keys, with the head compare-and-set that lowers Open by the number of them other
// than a clearing reset's and clears Clearing when it deletes the clearing reset's key that it names.
// It deletes at most what one batch holds beside the head: the caller deletes the rest with the head
// that the batch wrote.
func DrainDelete(generation uint64, role string, head ControlHead, headRevision uint64, remaining []LiveOperation) (Batch, error) {
	var deletes []KeyOp
	for _, op := range remaining[:min(len(remaining), MaxBatchOps-1)] {
		switch {
		case op.Operation.Kind != ControlOperationClearingReset:
			if head.Open == 0 {
				return Batch{}, fmt.Errorf("%w: open is 0 beside %s", ErrControlHead, op.Key)
			}
			head.Open--
		case op.Operation.ID == head.Clearing:
			head.Clearing = ""
		}
		deletes = append(deletes, DeleteOp(op.Key, op.Revision))
	}
	lowered, err := headOp(generation, role, head, HeadRead{Revision: headRevision, Found: true})
	if err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteDrainDelete}, append([]KeyOp{lowered}, deletes...)...), nil
}

func controlOf(req ControlRequest) (ControlRecord, error) {
	if req.Digest != ControlCommandDigest(req.Command) {
		return ControlRecord{}, fmt.Errorf("%w: the digest is not its command's", ErrAdmissionReuse)
	}
	return ControlRecord{ID: req.ID, State: ControlAdmitted, Command: req.Command, Digest: req.Digest, Owner: req.Owner, Scope: slices.Clone(req.Scope), Role: req.Role, AttemptID: req.AttemptID}, nil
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
