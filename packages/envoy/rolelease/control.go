package rolelease

import (
	"strings"
	"time"
)

// ControlHead is the value of a role's legacy CONTROL head, ctl.<generation>.<role>: Closed is the
// activation id while a prepare holds the role and empty while it is open, ReopenedAt the
// server-stored time of the last abort and zero before the first, and Open the count of the role's
// operation keys. The codec takes no N_ctl: only the start decision caps Open.
type ControlHead struct {
	Closed     string
	ReopenedAt time.Time
	Open       uint64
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
// id, which equals the key's, its kind, and the executor connection that started it.
type ControlOperation struct {
	ID       string
	Kind     ControlOperationKind
	Executor string
}

type controlHeadWire struct {
	Closed     *string `json:"closed,omitzero"`
	ReopenedAt *string `json:"reopened_at,omitzero"`
	Open       *uint64 `json:"open,omitzero"`
}

type controlOperationWire struct {
	ID       *string `json:"id,omitzero"`
	Kind     *string `json:"kind,omitzero"`
	Executor *string `json:"executor,omitzero"`
}

func controlHeadKey(generation uint64, role string) string {
	return "ctl." + generationToken(generation) + "." + role
}

func controlOperationKey(generation uint64, role, id string) string {
	return controlHeadKey(generation, role) + "." + id
}

func parseControlHeadKey(key string) (uint64, string, error) {
	tokens := strings.Split(key, ".")
	if len(tokens) < 3 || len(tokens) > 4 || tokens[0] != "ctl" {
		return 0, "", malformed(KindControlHead, key, "the key is not ctl.<generation>.<role>")
	}
	generation, err := parseGenerationToken(KindControlHead, key, tokens[1])
	if err != nil {
		return 0, "", err
	}
	role := strings.Join(tokens[2:], ".")
	if !validRoleToken(role) {
		return 0, "", malformed(KindControlHead, key, "%q is no role key", role)
	}
	return generation, role, nil
}

func parseControlOperationKey(key string) (uint64, string, string, error) {
	tokens := strings.Split(key, ".")
	if len(tokens) < 4 || len(tokens) > 5 || tokens[0] != "ctl" {
		return 0, "", "", malformed(KindControlOperation, key, "the key is not ctl.<generation>.<role>.<id>")
	}
	generation, err := parseGenerationToken(KindControlOperation, key, tokens[1])
	if err != nil {
		return 0, "", "", err
	}
	role, id := strings.Join(tokens[2:len(tokens)-1], "."), tokens[len(tokens)-1]
	if !validRoleToken(role) {
		return 0, "", "", malformed(KindControlOperation, key, "%q is no role key", role)
	}
	if !isLowerHex(id, 64) && !isLowerHex(id, 32) {
		return 0, "", "", malformed(KindControlOperation, key, "%q is not an operation id of 64 or 32 lowercase hex characters", id)
	}
	return generation, role, id, nil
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
	if _, _, err := parseControlHeadKey(key); err != nil {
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
	if c.err != nil {
		return ControlHead{}, c.err
	}
	return head, nil
}

// EncodeControlOperation encodes the operation key's value stored at key. It refuses a value that
// DecodeControlOperation would refuse.
func EncodeControlOperation(key string, operation ControlOperation) ([]byte, error) {
	data, err := encodeCanonical(controlOperationWire{ID: new(operation.ID), Kind: new(string(operation.Kind)), Executor: new(operation.Executor)})
	if err != nil {
		return nil, err
	}
	if _, err := DecodeControlOperation(key, data); err != nil {
		return nil, err
	}
	return data, nil
}

// DecodeControlOperation strictly decodes the operation key's value stored at key: its id equals
// the key's, and the id's form matches its kind.
func DecodeControlOperation(key string, data []byte) (ControlOperation, error) {
	_, _, keyID, err := parseControlOperationKey(key)
	if err != nil {
		return ControlOperation{}, err
	}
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
	if c.err == nil && operation.ID != keyID {
		c.fail("member \"id\" is %q, and the key's id %q", operation.ID, keyID)
	}
	if c.err != nil {
		return ControlOperation{}, c.err
	}
	return operation, nil
}
