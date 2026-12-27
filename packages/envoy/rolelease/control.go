package rolelease

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// ControlHead is the value of a role's legacy CONTROL head, ctl.<generation>.<role>: Closed is the
// activation id while a prepare holds the role and empty while it is open, ReopenedAt the
// server-stored time of the last abort and zero before the first, Open the count of the role's
// operation keys other than a clearing reset's, and Clearing the id of the clearing reset that last
// took the place reserved beyond N_ctl, empty once its real result or the drain's delete frees the
// place. The codec takes no N_ctl: only the start decision caps Open.
type ControlHead struct {
	Closed     string
	ReopenedAt time.Time
	Open       uint64
	Clearing   string
}

// ControlOperationKind is the kind of a legacy CONTROL operation key.
type ControlOperationKind string

// A caller-visible CONTROL operation's id is the 64-character id-hash of its adm.<generation>.<id-hash>
// key; a maintenance operation's or a clearing reset's id is a 128-bit random id, 32 lowercase hex
// characters. The maintenance kinds are the legacy executor's renewal, reap and takeover claim
// write.
const (
	ControlOperationCaller        ControlOperationKind = "control"
	ControlOperationRenewal       ControlOperationKind = "renewal"
	ControlOperationReap          ControlOperationKind = "reap"
	ControlOperationTakeover      ControlOperationKind = "takeover"
	ControlOperationClearingReset ControlOperationKind = "clearing_reset"
)

// ControlOperation is the value of an operation key, ctl.<generation>.<role>.<id>: the operation's
// id, which equals the key's, its kind, and who started it. Executor is the physical attempt, the
// executor connection that started it, and StartedBy the verified principal of the start request
// with the process instance that the request stated. The zero StartedBy is an unknown starter, which
// a value written without that member has. Ended is the starter's own report that the attempt has
// ended; an end that the server's times show is never stored here. A clearing reset alone has
// Clears, the <id> of the counted ended operation key that it clears.
type ControlOperation struct {
	ID        string
	Kind      ControlOperationKind
	Executor  string
	StartedBy ExecutorIdentity
	Ended     bool
	Clears    string
}

type controlHeadWire struct {
	Closed     *string `json:"closed,omitzero"`
	ReopenedAt *string `json:"reopened_at,omitzero"`
	Open       *uint64 `json:"open,omitzero"`
	Clearing   *string `json:"clearing,omitzero"`
}

type controlOperationWire struct {
	ID        *string       `json:"id,omitzero"`
	Kind      *string       `json:"kind,omitzero"`
	Executor  *string       `json:"executor,omitzero"`
	StartedBy *executorWire `json:"started_by,omitzero"`
	Ended     *bool         `json:"ended,omitzero"`
	Clears    *string       `json:"clears,omitzero"`
}

// EncodeControlHead encodes the head stored at key. It refuses a head that DecodeControlHead would
// refuse.
func EncodeControlHead(key string, head ControlHead) ([]byte, error) {
	wire := controlHeadWire{Open: new(head.Open)}
	if head.Closed != "" {
		wire.Closed = new(head.Closed)
	}
	if !head.ReopenedAt.IsZero() {
		wire.ReopenedAt = new(formatFixedTime(head.ReopenedAt))
	}
	if head.Clearing != "" {
		wire.Clearing = new(head.Clearing)
	}
	data, err := encodeCanonical(wire)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeControlHead(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeControlHead strictly decodes the head stored at key. It refuses only a malformed value:
// any open count from 0 to 2^53-1 decodes, whatever N_ctl a replica uses.
func DecodeControlHead(key string, data []byte) (ControlHead, error) {
	if _, err := keyOf(KindControlHead, key); err != nil {
		return ControlHead{}, err
	}
	var wire controlHeadWire
	if err := decodeStrict(KindControlHead, key, data, &wire); err != nil {
		return ControlHead{}, err
	}
	c := recordCheck{kind: KindControlHead, key: key}
	head := ControlHead{Open: c.counter("open", wire.Open, 0)}
	if wire.Closed != nil {
		head.Closed = c.hex("closed", wire.Closed, 32)
	}
	if wire.ReopenedAt != nil {
		head.ReopenedAt = c.time("reopened_at", wire.ReopenedAt)
	}
	if wire.Clearing != nil {
		head.Clearing = c.hex("clearing", wire.Clearing, 32)
	}
	if c.err != nil {
		return ControlHead{}, c.err
	}
	return head, nil
}

// EncodeControlOperation encodes the operation key's value stored at key. It refuses a value that
// DecodeControlOperation would refuse.
func EncodeControlOperation(key string, operation ControlOperation) ([]byte, error) {
	wire := controlOperationWire{ID: new(operation.ID), Kind: new(string(operation.Kind)), Executor: new(operation.Executor)}
	if operation.StartedBy != (ExecutorIdentity{}) {
		wire.StartedBy = executorToWire(&operation.StartedBy)
	}
	if operation.Ended {
		wire.Ended = new(true)
	}
	if operation.Clears != "" {
		wire.Clears = new(operation.Clears)
	}
	data, err := encodeCanonical(wire)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeControlOperation(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeControlOperation strictly decodes the operation key's value stored at key: its id equals
// the key's, the id's form matches its kind, and a clearing reset's key alone holds clears, a 64- or
// 32-character lowercase hex id. A value without started_by decodes with an unknown starter, and then
// holds no end, since nobody could have reported one.
func DecodeControlOperation(key string, data []byte) (ControlOperation, error) {
	info, err := keyOf(KindControlOperation, key)
	if err != nil {
		return ControlOperation{}, err
	}
	keyID := info.OperationID
	var wire controlOperationWire
	if err := decodeStrict(KindControlOperation, key, data, &wire); err != nil {
		return ControlOperation{}, err
	}
	c := recordCheck{kind: KindControlOperation, key: key}
	operation := ControlOperation{
		ID:       c.text("id", wire.ID),
		Kind:     ControlOperationKind(c.text("kind", wire.Kind)),
		Executor: c.text("executor", wire.Executor),
	}
	if starter := executorFromWire(&c, "started_by", wire.StartedBy); starter != nil {
		operation.StartedBy = *starter
	}
	if operation.Ended = c.flag("ended", wire.Ended); operation.Ended && wire.StartedBy == nil {
		c.fail("member \"ended\" is on a key that names no starter, whose report alone sets it")
	}
	switch operation.Kind {
	case ControlOperationCaller:
		if !isLowerHex(operation.ID, 64) {
			c.fail("a caller-visible CONTROL operation's id is not a 64-character lowercase hex id-hash")
		}
	case ControlOperationRenewal, ControlOperationReap, ControlOperationTakeover, ControlOperationClearingReset:
		if !isLowerHex(operation.ID, 32) {
			c.fail("a %s operation's id is not 32 lowercase hex characters", operation.Kind)
		}
	default:
		c.fail("member \"kind\" is %q, no CONTROL operation kind", operation.Kind)
	}
	switch {
	case c.err != nil:
	case operation.ID != keyID:
		c.fail("member \"id\" is %q, and the key's id %q", operation.ID, keyID)
	case operation.Kind == ControlOperationClearingReset && wire.Clears == nil:
		c.fail("a clearing reset's key holds no member \"clears\"")
	case operation.Kind != ControlOperationClearingReset && wire.Clears != nil:
		c.fail("member \"clears\" is on a %s operation's key, not a clearing reset's", operation.Kind)
	case wire.Clears != nil && !isLowerHex(*wire.Clears, 64) && !isLowerHex(*wire.Clears, 32):
		c.fail("member \"clears\" is not a 64- or 32-character lowercase hex id")
	case wire.Clears != nil:
		operation.Clears = *wire.Clears
	}
	if c.err != nil {
		return ControlOperation{}, c.err
	}
	return operation, nil
}

// ControlState is the state of a CONTROL admission record.
type ControlState string

// The states of a CONTROL record. Its dispatch claim permits one dispatch and its executor-start
// claim one legacy act; a done record holds the known real result; an effect-unknown record is
// frozen and never executes again; a never-executed record is a move's close of a record with no
// won start claim.
const (
	ControlAdmitted      ControlState = "admitted"
	ControlDispatched    ControlState = "dispatched"
	ControlStarted       ControlState = "started"
	ControlDone          ControlState = "done"
	ControlEffectUnknown ControlState = "effect_unknown"
	ControlNeverExecuted ControlState = "never_executed"
)

// ExecutorIdentity is the identity of the executor that won a CONTROL start, on an admission
// record or an operation key: its verified kind and identity, its session, which a session executor
// names and a listener leaves empty, and as Process the executor instance id that it states in its
// start request.
type ExecutorIdentity struct {
	Kind     CallerKind
	Identity string
	Session  string
	Process  string
}

// ControlRecord is the CONTROL arm of an admission record: the CONTROL id that its key hashes, the
// canonical command, its digest, the verified owner and scope, the original attempt id, the
// dispatch claim, the executor-start claim with the verified identity of the executor that won it,
// the known real result, and the activation id of a move's close. Only a won start claim names an
// executor. A done record can hold a move's effect-unknown close, since the original executor's
// late real result still lands over the frozen uncertain state.
type ControlRecord struct {
	ID           string
	State        ControlState
	Command      string
	Digest       string
	Owner        SendingCaller
	Scope        []string
	Role         string
	AttemptID    string
	DispatchedAt time.Time
	StartedBy    *ExecutorIdentity
	StartedAt    time.Time
	Result       string
	ClosedBy     string
}

type executorWire struct {
	Kind     *string `json:"kind,omitzero"`
	Identity *string `json:"identity,omitzero"`
	Session  *string `json:"session,omitzero"`
	Process  *string `json:"process,omitzero"`
}

type controlWire struct {
	ID           *string       `json:"id,omitzero"`
	State        *string       `json:"state,omitzero"`
	Command      *string       `json:"command,omitzero"`
	Digest       *string       `json:"command_digest,omitzero"`
	Owner        *callerWire   `json:"owner,omitzero"`
	Scope        *[]string     `json:"scope,omitzero"`
	Role         *string       `json:"role,omitzero"`
	AttemptID    *string       `json:"attempt_id,omitzero"`
	DispatchedAt *string       `json:"dispatched_at,omitzero"`
	StartedBy    *executorWire `json:"started_by,omitzero"`
	StartedAt    *string       `json:"started_at,omitzero"`
	Result       *string       `json:"result,omitzero"`
	ClosedBy     *string       `json:"closed_by,omitzero"`
}

func executorToWire(executor *ExecutorIdentity) *executorWire {
	if executor == nil {
		return nil
	}
	wire := &executorWire{Kind: new(string(executor.Kind)), Identity: new(executor.Identity), Process: new(executor.Process)}
	if executor.Session != "" {
		wire.Session = new(executor.Session)
	}
	return wire
}

func executorFromWire(c *recordCheck, member string, w *executorWire) *ExecutorIdentity {
	if w == nil {
		return nil
	}
	executor := &ExecutorIdentity{
		Kind:     CallerKind(c.text(member+".kind", w.Kind)),
		Identity: c.text(member+".identity", w.Identity),
	}
	if c.present(member+".process", w.Process != nil) {
		executor.Process = *w.Process
	}
	if w.Session != nil {
		executor.Session = *w.Session
		if !native.ValidNativeSessionID(executor.Session) {
			c.fail("member %q is no session id", member+".session")
		}
	}
	switch {
	case !executor.Kind.sends() && executor.Kind != CallerListener:
		c.fail("member %q is %q, no caller kind", member+".kind", executor.Kind)
	case executor.Kind == CallerSession && executor.Session == "":
		c.fail("member %q is missing from a session executor", member+".session")
	case executor.Kind == CallerListener && w.Session != nil:
		c.fail("member %q is present on a listener executor", member+".session")
	case executor.Process == "" || !isClientInstanceID(executor.Process):
		c.fail("member %q is no executor instance id", member+".process")
	}
	return executor
}

func controlToWire(r ControlRecord) *controlWire {
	scope := slices.Clone(r.Scope)
	if scope == nil {
		scope = []string{}
	}
	wire := &controlWire{
		ID:        new(r.ID),
		State:     new(string(r.State)),
		Command:   new(r.Command),
		Digest:    new(r.Digest),
		Owner:     callerToWire(&r.Owner),
		Scope:     &scope,
		Role:      new(r.Role),
		AttemptID: new(r.AttemptID),
		StartedBy: executorToWire(r.StartedBy),
	}
	if !r.DispatchedAt.IsZero() {
		wire.DispatchedAt = new(formatFixedTime(r.DispatchedAt))
	}
	if !r.StartedAt.IsZero() {
		wire.StartedAt = new(formatFixedTime(r.StartedAt))
	}
	if r.Result != "" {
		wire.Result = new(r.Result)
	}
	if r.ClosedBy != "" {
		wire.ClosedBy = new(r.ClosedBy)
	}
	return wire
}

func controlFromWire(c *recordCheck, w controlWire) ControlRecord {
	r := ControlRecord{
		ID:        c.text("id", w.ID),
		State:     ControlState(c.text("state", w.State)),
		Command:   c.text("command", w.Command),
		Digest:    c.hex("command_digest", w.Digest, 64),
		Role:      c.text("role", w.Role),
		AttemptID: c.text("attempt_id", w.AttemptID),
	}
	if owner := callerFromWire(c, "owner", w.Owner); c.present("owner", owner != nil) {
		r.Owner = *owner
	}
	if c.present("scope", w.Scope != nil) {
		r.Scope = *w.Scope
	}
	if w.DispatchedAt != nil {
		r.DispatchedAt = c.time("dispatched_at", w.DispatchedAt)
	}
	r.StartedBy = executorFromWire(c, "started_by", w.StartedBy)
	if w.StartedAt != nil {
		r.StartedAt = c.time("started_at", w.StartedAt)
	}
	if w.Result != nil {
		r.Result = c.text("result", w.Result)
	}
	if w.ClosedBy != nil {
		r.ClosedBy = c.hex("closed_by", w.ClosedBy, 32)
	}
	return r
}

func checkControl(c *recordCheck, r ControlRecord) {
	if c.err != nil {
		return
	}
	if !isRoleKeyToken(r.Role) {
		c.fail("member \"role\" is %q, no role key", r.Role)
	}
	for i, project := range r.Scope {
		if !isProjectToken(project) || (i > 0 && r.Scope[i-1] >= project) {
			c.fail("member \"scope\" is not an ascending list of distinct projects")
			break
		}
	}
	dispatched, started := !r.DispatchedAt.IsZero(), !r.StartedAt.IsZero()
	if started != (r.StartedBy != nil) {
		c.fail("the executor-start claim names the executor that won it and its time together, and a record with no won start claim names no executor")
	}
	if started && !dispatched {
		c.fail("an executor-start claim follows the dispatch claim")
	}
	result, closed := r.Result != "", r.ClosedBy != ""
	var fits bool
	switch r.State {
	case ControlAdmitted:
		fits = !dispatched && !started && !result && !closed
	case ControlDispatched:
		fits = dispatched && !started && !result && !closed
	case ControlStarted:
		fits = started && !result && !closed
	case ControlDone:
		fits = started && result
	case ControlEffectUnknown:
		fits = started && !result
	case ControlNeverExecuted:
		fits = !started && !result && closed
	default:
		c.fail("member \"state\" is %q, no CONTROL state", r.State)
		return
	}
	if !fits {
		c.fail("a CONTROL record in state %q holds a dispatch claim %t, an executor-start claim %t, a real result %t and a move's close %t", r.State, dispatched, started, result, closed)
	}
}
