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
// record, admitted, with the command, digest, owner, scope and original attempt. It takes the role's
// open head in the same batch, by the rule of AdmitLegacyAction.
func AdmitControl(key string, req ControlRequest, route LegacyRoute) (ControlRecord, Batch, error) {
	record, err := controlOf(req)
	if err != nil {
		return ControlRecord{}, Batch{}, err
	}
	guard, err := route.guard(key, record.Role)
	if err != nil {
		return ControlRecord{}, Batch{}, err
	}
	value, err := EncodeAdmissionRecord(key, AdmissionRecord{Control: &record})
	if err != nil {
		return ControlRecord{}, Batch{}, err
	}
	return record, NewBatch(LeaseBucket, []WriteKind{WriteNewAdmission}, CreateOp(key, value), guard), nil
}

// AdmitSupersedingControl is the fresh admission of a same-id CONTROL retry over a record that a move
// closed failed, never executed: the compare-and-set at that record's revision, so exactly one
// retry is admitted. It refuses every other record, and a request that the record does not bind.
//
// The retry takes the routing of any new request on the role's state. Under an Active lease the
// record's revision is its only condition: the lease stays for its generation, so no later move has to
// list the retry. With no lease, after a loss, it takes the open head by the rule of AdmitLegacyAction,
// and while a move holds the role it is refused with ErrConflictingPreparation.
func AdmitSupersedingControl(key string, closed Entry, req ControlRequest, route LegacyRoute) (ControlRecord, Batch, error) {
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
	ops := []KeyOp{op}
	switch guard, err := route.guard(key, record.Role); {
	case errors.Is(err, ErrRoleLeased):
	case err != nil:
		return ControlRecord{}, Batch{}, err
	default:
		ops = append(ops, guard)
	}
	return record, NewBatch(LeaseBucket, []WriteKind{WriteSupersedingAdmission}, ops...), nil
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

// LiveOperation is one operation key of a role as read. Operation.Ended holds the starter's own
// report that its attempt has ended; Ended holds the role service's separate verdict from the
// server's own times, so the two forms stay separate.
type LiveOperation struct {
	Key       string
	Revision  uint64
	Operation ControlOperation
	Ended     bool
}

func (o LiveOperation) ended() bool { return o.Operation.Ended || o.Ended }

type operationSet struct {
	counted  map[string]bool
	clearing *LiveOperation
}

func readOperationSet(generation uint64, role string, operations []LiveOperation) (operationSet, error) {
	set := operationSet{counted: make(map[string]bool, len(operations))}
	for i, op := range operations {
		id, err := OperationRead{Key: op.Key, Operation: op.Operation, Found: true}.id(generation, role)
		switch {
		case err != nil:
			return operationSet{}, err
		case set.counted[id] || set.clearing != nil && set.clearing.Key == op.Key:
			return operationSet{}, fmt.Errorf("%w: %s is named twice", ErrInvalidRequest, op.Key)
		case op.Operation.Kind != ControlOperationClearingReset:
			set.counted[id] = true
		case set.clearing != nil:
			return operationSet{}, fmt.Errorf("%w: %s and %s are both a clearing reset's key", ErrInvalidRequest, set.clearing.Key, op.Key)
		default:
			set.clearing = &operations[i]
		}
	}
	return set, nil
}

func (s operationSet) accounts(head ControlHead) error {
	var clearing string
	if s.clearing != nil {
		clearing = s.clearing.Operation.ID
	}
	if uint64(len(s.counted)) != head.Open || clearing != head.Clearing {
		return fmt.Errorf("the keys are %d counted ones and the clearing reset %q, and the head counts %d and names %q", len(s.counted), clearing, head.Open, head.Clearing)
	}
	return nil
}

// ControlClaim is a caller-visible CONTROL's admission record as read, and the time its claim
// records.
type ControlClaim struct {
	Key  string
	Read Entry
	At   time.Time
}

// maxDrainMessages is the most matching subjects that the server gives in the drain's one answer.
const maxDrainMessages = 1024

// MaxControlOpen is the highest N_ctl. The drain's one answer must hold the head, every counted
// operation, the reserved clearing reset and the delete markers that their collector has not purged
// yet, all within maxDrainMessages.
const MaxControlOpen = 1000

// ControlStart is the input of DecideControlStart: the role's head as read (nil when absent) at its
// revision (0 when absent), every operation key of the role in one listing with OperationsUpTo, the
// stream sequence that the listing reflects, the cap N_ctl that the role service supplies, the new
// operation with its physical attempt in Executor (a clearing reset names in Clears the counted
// ended key that it clears), the VerifiedCaller that the start request's connection authenticated
// as, the restart-unique instance id that the request states, and for a caller-visible CONTROL its
// admission record of the same role and generation. The operation key and, for a caller-visible
// CONTROL, the admission record's start claim record the caller's kind, identity and session with
// the stated instance id as Process.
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
// claim, which moves its dispatched record to started, so one claim permits one legacy act. It
// records the verified principal and stated instance id on every operation key, refuses any start
// that states no instance id before any effect, refuses a start whose record a move closed, and
// refuses any start over a listing that names a key twice or a key of another role or generation.
// It answers ErrControlUnavailable while the head is closed and while Clearing names a clearing
// reset that Operations does not list with its attempt ended. Any other operation than a clearing
// reset answers ErrControlUnavailable while Open is at N_ctl, and its start raises Open. A clearing
// reset takes the one place reserved beyond N_ctl, only while every other key's attempt has ended
// and for a counted ended key, which its Clears names; one that takes the place of an ended reset
// names that reset's counted key while that key still exists. Its start writes its id into
// Clearing, leaves Open as it is, and deletes the key of an ended clearing reset, whose place it
// takes. It answers ErrControlUnavailable over a listing older than the head, or one that does not
// account for it, as many counted keys as Open says and a clearing reset's key exactly when
// Clearing names it, since such a listing can omit a live key. Each batch that creates or deletes
// an operation key also writes the head, so the head's condition covers every key that the start
// was decided from.
func DecideControlStart(s ControlStart) (Batch, error) {
	if s.Instance == "" {
		return Batch{}, fmt.Errorf("%w: the start states no executor instance", ErrInvalidRequest)
	}
	if s.NCtl > MaxControlOpen {
		return Batch{}, fmt.Errorf("%w: N_ctl %d is above %d", ErrInvalidRequest, s.NCtl, MaxControlOpen)
	}
	set, err := readOperationSet(s.Generation, s.Role, s.Operations)
	if err != nil {
		return Batch{}, err
	}
	head := ControlHead{}
	if s.Head != nil {
		head = *s.Head
	}
	if head.Closed != "" {
		return Batch{}, fmt.Errorf("%w: a move holds the role's head", ErrControlUnavailable)
	}
	if head.Clearing != "" && (set.clearing == nil || set.clearing.Operation.ID != head.Clearing || !set.clearing.ended()) {
		return Batch{}, fmt.Errorf("%w: clearing reset %s holds the reserved place, and no listed key shows its attempt ended", ErrControlUnavailable, head.Clearing)
	}
	var ops []KeyOp
	if s.Operation.Kind == ControlOperationClearingReset {
		taken, err := clearingResetStart(s, head, set)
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
	operation := s.Operation
	operation.StartedBy = startedBy(s.Caller, s.Instance)
	operation.Ended = false
	value, err := EncodeControlOperation(opKey, operation)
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

func clearingResetStart(s ControlStart, head ControlHead, set operationSet) ([]KeyOp, error) {
	if s.OperationsUpTo < s.HeadRevision {
		return nil, fmt.Errorf("%w: the operation keys were listed at %d, before the head's revision %d", ErrControlUnavailable, s.OperationsUpTo, s.HeadRevision)
	}
	if live := slices.IndexFunc(s.Operations, func(op LiveOperation) bool { return !op.ended() }); live >= 0 {
		return nil, fmt.Errorf("%w: the attempt of %s has not ended", ErrControlUnavailable, s.Operations[live].Key)
	}
	if err := set.accounts(head); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrControlUnavailable, err)
	}
	clears := s.Operation.Clears
	if !set.counted[clears] {
		return nil, fmt.Errorf("%w: clears %q names no counted ended operation key of the role", ErrInvalidRequest, clears)
	}
	replaced := set.clearing
	if replaced == nil {
		return nil, nil
	}
	if held := replaced.Operation.Clears; clears != held && set.counted[held] {
		return nil, fmt.Errorf("%w: clears %q, and the ended reset's counted key %s still exists", ErrInvalidRequest, clears, held)
	}
	return []KeyOp{DeleteOp(replaced.Key, replaced.Revision)}, nil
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
	starter := startedBy(s.Caller, s.Instance)
	record.StartedBy = &starter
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

// OperationRead is one read of an operation key as the result and end decisions take it: its key
// and, with Found, the operation that it holds at Revision. Without Found the key holds none only
// where Absent reports a delete marker or the leader's check of a reading of absence; a bare "not
// found" answer is no absence.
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
// request's verified kind, identity and session are the recorded ones, and the instance id that it
// states is the recorded process, on whatever connection it comes; any other result writes nothing
// and is stale. A maintenance operation or a clearing reset has no record, so its result counts
// only while its operation key exists with a recorded starter whose verified kind, identity,
// session, stated process and physical attempt match the request; an equal Executor text alone or a
// key without starter evidence is stale and writes nothing. The ctl part writes only while the
// operation's key exists and, for a clearing reset, Clearing names the reset: in one batch with the
// record, the operation's key is deleted with the head compare-and-set, which lowers Open, or for a
// clearing reset clears Clearing, leaves Open as it is for the reset's own key, and deletes the
// counted key that its Clears names, lowering Open by one, only while that key exists. Otherwise
// the result is stale, and the caller-visible record that it meets still takes the result alone
// while the record holds the frozen uncertain state, a won start claim with no result. A record
// that already holds the result answers it again with no write, and refuses another one. A read
// that proves neither a key nor its absence is refused with ErrAbsenceUnconfirmed, so no result
// leaves a key counted behind it.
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
	case !visible && !matchesAttempt(in.Operation.Operation, in.Executor, in.Caller, in.Instance):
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

func startedBy(caller VerifiedCaller, instance string) ExecutorIdentity {
	return ExecutorIdentity{Kind: caller.Kind, Identity: caller.Identity, Session: caller.Session, Process: instance}
}

// An unknown starter is the zero identity, which a request that names nobody would equal.
func matchesStarter(recorded ExecutorIdentity, caller VerifiedCaller, instance string) bool {
	return recorded != (ExecutorIdentity{}) && recorded == startedBy(caller, instance)
}

func matchesAttempt(op ControlOperation, executor string, caller VerifiedCaller, instance string) bool {
	return op.Executor == executor && matchesStarter(op.StartedBy, caller, instance)
}

func wonStartClaim(record ControlRecord, in ControlResultInput) bool {
	winner := record.StartedBy
	return winner != nil && in.Attempt.ID == record.AttemptID && in.Attempt.Executor == *winner &&
		matchesStarter(*winner, in.Caller, in.Instance)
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

// ControlEndInput is the input of DecideControlEnd: the read of the operation's key, and the
// report's request: the physical attempt that it says has ended, the VerifiedCaller that its
// connection authenticated as, and the instance id that it states.
type ControlEndInput struct {
	Generation uint64
	Role       string
	Operation  OperationRead
	Executor   string
	Caller     VerifiedCaller
	Instance   string
}

// ControlEndDecision is DecideControlEnd's answer: the batch that must land before the report is
// acknowledged, nil when there is nothing to write, and Stale when the report proves no end.
type ControlEndDecision struct {
	Batch *Batch
	Stale bool
}

// DecideControlEnd decides an executor's report that its attempt has ended, for every kind of
// operation. The report counts only where its verified kind, identity and session, the instance id
// that it states and its attempt are those that the operation's key keeps; any other one, and one on
// a key of an unknown starter, writes nothing and is stale. The batch sets Ended on that key alone.
// It leaves the head, since an end only turns a live key into an ended one, so a start or a drain
// that was decided under the same head stays right. A key that holds its end already, or that is
// confirmed gone, answers the report again with no write, so no repeat makes a result or a delete
// fail at the key's revision. A read that proves neither the key nor its absence is refused with
// ErrAbsenceUnconfirmed.
func DecideControlEnd(in ControlEndInput) (ControlEndDecision, error) {
	if _, err := in.Operation.id(in.Generation, in.Role); err != nil {
		return ControlEndDecision{}, err
	}
	if !in.Operation.Found {
		return ControlEndDecision{}, nil
	}
	if !matchesAttempt(in.Operation.Operation, in.Executor, in.Caller, in.Instance) {
		return ControlEndDecision{Stale: true}, nil
	}
	if in.Operation.Operation.Ended {
		return ControlEndDecision{}, nil
	}
	operation := in.Operation.Operation
	operation.Ended = true
	value, err := EncodeControlOperation(in.Operation.Key, operation)
	if err != nil {
		return ControlEndDecision{}, err
	}
	batch := NewBatch(LeaseBucket, []WriteKind{WriteControlEnd}, UpdateOp(in.Operation.Key, value, in.Operation.Revision))
	return ControlEndDecision{Batch: &batch}, nil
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
	if len(a.Messages) > maxDrainMessages {
		return fmt.Errorf("%w: it holds %d messages, and one answer has at most %d", ErrDrainAnswer, len(a.Messages), maxDrainMessages)
	}
	var last uint64
	named := make(map[string]bool, len(a.Messages))
	for _, m := range a.Messages {
		if m.Previous != last || m.Entry.Revision <= last {
			return fmt.Errorf("%w: the message at %d names %d as the one before it, and %d came before it", ErrDrainAnswer, m.Entry.Revision, m.Previous, last)
		}
		if named[m.Entry.Key] {
			return fmt.Errorf("%w: it holds two versions of %s", ErrDrainAnswer, m.Entry.Key)
		}
		last, named[m.Entry.Key] = m.Entry.Revision, true
	}
	if a.End.Pending != 0 || a.End.Last != last {
		return fmt.Errorf("%w: its end names %d pending and the last sequence %d, after the message at %d", ErrDrainAnswer, a.End.Pending, a.End.Last, last)
	}
	return nil
}

// DrainState is the drain decided from one answer: the head that the answer held, complete when every
// operation key is gone by a real result or is effect-unknown with its attempt ended, and those
// remaining keys. Reset is the claim reset of the activation, whose answer is also the legacy base
// that the move quiesces and commits on: zero until WithReset states it, and carried from each decision
// to the next.
type DrainState struct {
	Head      HeadRead
	Complete  bool
	Remaining []LiveOperation
	Reset     LegacyBase
}

// WithReset states the leader read that the activation's claim reset answered. An activation has one:
// another read than the one that an earlier slice of its deletes named is refused.
func (d DrainState) WithReset(reset LegacyBase) (DrainState, error) {
	if reset.Revision == 0 {
		return DrainState{}, fmt.Errorf("%w: the claim reset names no leader revision", ErrIncompleteEvidence)
	}
	if d.Reset != (LegacyBase{}) && d.Reset != reset {
		return DrainState{}, fmt.Errorf("%w: the claim reset is %+v, and the drain's deletes name %+v", ErrIncompleteEvidence, reset, d.Reset)
	}
	d.Reset = reset
	return d, nil
}

func (d DrainState) empty(activationID string) error {
	head := d.Head.Head
	if !d.Complete || len(d.Remaining) > 0 || !d.Head.Found || head.Closed != activationID || head.Open != 0 || head.Clearing != "" {
		return fmt.Errorf("%w: the CONTROL drain of activation %q is not empty: complete %t, %d keys left, head %+v", ErrIncompleteEvidence, activationID, d.Complete, len(d.Remaining), d.Head)
	}
	return nil
}

// DecideDrain decides a move's drain of the role's operations from one answer. Only a whole answer
// counts, an unbroken chain up to the server's end with nothing pending, that names each key once and
// no key but the role's, holds the head, closed by this activation, at or above the prepare's
// acknowledged sequence, and accounts for it: as many counted keys as Open says, and a clearing
// reset's key exactly when Clearing names it. A delete marker is not a key. A key whose attempt has
// ended neither by its stored end report nor by the caller's separate server-time verdict in ended
// keeps the drain open. before is the activation's drain as decided last, the zero state at first:
// its claim reset stays the activation's own, and one of another activation is refused.
func DecideDrain(generation uint64, role, activationID string, prepareAck uint64, answer DrainAnswer, ended map[string]bool, before DrainState) (DrainState, error) {
	headKey, err := FormatKey(KeyInfo{Kind: KindControlHead, Generation: generation, Role: role})
	if err != nil {
		return DrainState{}, err
	}
	if err := answer.whole(); err != nil {
		return DrainState{}, err
	}
	var head HeadRead
	var operations []LiveOperation
	for _, m := range answer.Messages {
		e := m.Entry
		switch {
		case e.Key != headKey && !strings.HasPrefix(e.Key, headKey+"."):
			return DrainState{}, fmt.Errorf("%w: it holds %s, no CONTROL key of role %s", ErrDrainAnswer, e.Key, role)
		case e.Deleted:
		case e.Key == headKey:
			head = HeadRead{Revision: e.Revision, Found: true}
			if head.Head, err = DecodeControlHead(headKey, e.Value); err != nil {
				return DrainState{}, err
			}
		default:
			operation, err := DecodeControlOperation(e.Key, e.Value)
			if err != nil {
				return DrainState{}, err
			}
			operations = append(operations, LiveOperation{Key: e.Key, Revision: e.Revision, Operation: operation, Ended: ended[e.Key]})
		}
	}
	switch {
	case !head.Found:
		return DrainState{}, fmt.Errorf("%w: it holds no head", ErrDrainAnswer)
	case head.Revision < prepareAck:
		return DrainState{}, fmt.Errorf("%w: its head at %d predates the prepare at %d", ErrDrainAnswer, head.Revision, prepareAck)
	case head.Head.Closed != activationID:
		return DrainState{}, fmt.Errorf("%w: its head is closed by %q", ErrDrainAnswer, head.Head.Closed)
	case before.Reset != (LegacyBase{}) && before.Head.Head.Closed != activationID:
		return DrainState{}, fmt.Errorf("%w: the drain before it is of activation %q", ErrInvalidRequest, before.Head.Head.Closed)
	}
	set, err := readOperationSet(generation, role, operations)
	if err == nil {
		err = set.accounts(head.Head)
	}
	if err != nil {
		return DrainState{}, fmt.Errorf("%w: %w", ErrDrainAnswer, err)
	}
	if slices.ContainsFunc(operations, func(op LiveOperation) bool { return !op.ended() }) {
		return DrainState{Head: head, Reset: before.Reset}, nil
	}
	return DrainState{Head: head, Complete: true, Remaining: operations, Reset: before.Reset}, nil
}

// DrainDelete is one slice of the delete, after the claim reset's answer, of the remaining
// effect-unknown keys of a complete drain, with the compare-and-set of its head. That lowers Open by
// the number of the slice's keys other than a clearing reset's, and clears Clearing when the slice
// deletes the clearing reset's key. A slice deletes at most what one batch holds beside the head: after
// each one the caller reads the whole set again and decides its drain anew from this one. It refuses a
// drain of another activation, role or generation, and one that is not complete, does not account for
// its head or names no claim reset.
func DrainDelete(generation uint64, role, activationID string, drain DrainState) (Batch, error) {
	head := drain.Head.Head
	switch {
	case !drain.Head.Found || head.Closed == "" || head.Closed != activationID:
		return Batch{}, fmt.Errorf("%w: the drain's head, found %t, is closed by %q, not by %q", ErrControlHead, drain.Head.Found, head.Closed, activationID)
	case !drain.Complete || slices.ContainsFunc(drain.Remaining, func(op LiveOperation) bool { return !op.ended() }):
		return Batch{}, fmt.Errorf("%w: the attempts of the role's operations have not all ended", ErrIncompleteEvidence)
	case drain.Reset.Revision == 0:
		return Batch{}, fmt.Errorf("%w: the drain names no claim reset", ErrIncompleteEvidence)
	}
	set, err := readOperationSet(generation, role, drain.Remaining)
	if err != nil {
		return Batch{}, err
	}
	if err := set.accounts(head); err != nil {
		return Batch{}, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
	}
	slice := drain.Remaining[:min(len(drain.Remaining), MaxBatchOps-1)]
	ops := make([]KeyOp, 1, len(slice)+1)
	for _, op := range slice {
		if op.Operation.Kind == ControlOperationClearingReset {
			head.Clearing = ""
		} else {
			head.Open--
		}
		ops = append(ops, DeleteOp(op.Key, op.Revision))
	}
	if ops[0], err = headOp(generation, role, head, drain.Head); err != nil {
		return Batch{}, err
	}
	return NewBatch(LeaseBucket, []WriteKind{WriteDrainDelete}, ops...), nil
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
