package rolelease

import "time"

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
// id, which equals the key's, its kind, the executor connection that started it, and for a clearing
// reset alone Clears, the <id> of the counted ended operation key that it clears.
type ControlOperation struct {
	ID       string
	Kind     ControlOperationKind
	Executor string
	Clears   string
}

type controlHeadWire struct {
	Closed     *string `json:"closed,omitzero"`
	ReopenedAt *string `json:"reopened_at,omitzero"`
	Open       *uint64 `json:"open,omitzero"`
	Clearing   *string `json:"clearing,omitzero"`
}

type controlOperationWire struct {
	ID       *string `json:"id,omitzero"`
	Kind     *string `json:"kind,omitzero"`
	Executor *string `json:"executor,omitzero"`
	Clears   *string `json:"clears,omitzero"`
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
// 32-character lowercase hex id.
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
