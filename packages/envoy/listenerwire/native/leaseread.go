package native

import (
	"bytes"
	"fmt"
	"slices"
)

// The answer of envoy.roles.v1.read.<kind>.<caller> is one JSON object: protocol, role (a token
// RoleMailboxSubject takes as a role), lease, then by the lease's kind:
//   - LeaseHeld: holder (a session id, ValidSessionID), then the holder's client instance as its
//     presence names it, client_instance_id, or instance_missing true for a client that sent none,
//     then holder_state, holder_generation, holder_epoch and serving_side;
//   - LeaseVacant: holder_generation, holder_epoch and serving_side. A release leaves the lease
//     with no holder and keeps its epoch pair, the count raised;
//   - LeaseNoLease: nothing more.
//
// A number is a whole number from 0 to JSONSequenceMax, and the decoder takes only the text the
// encoder writes (rolereceiptrequest.go says how). The TypeScript twin is decodeRoleLeaseRead in
// packages/contracts/src/envoy-native-roles.ts, and both run fixtures/envoy-native/role-lease-read.json.

// RoleLeaseRead is a decoded lease read. Holder, ClientInstanceID and HolderState are set for
// LeaseHeld alone, ClientInstanceID empty for a holder whose client sent no instance id
// (InstanceMissing); HolderGeneration, HolderEpoch and ServingSide are set for LeaseHeld and
// LeaseVacant, and LeaseNoLease sets none of them.
type RoleLeaseRead struct {
	Role             string
	Lease            LeaseKind
	Holder           string
	ClientInstanceID string
	HolderState      HolderState
	HolderGeneration uint64
	HolderEpoch      uint64
	ServingSide      ServingSide
}

// InstanceMissing reports whether a held lease's holder's client sent no instance id.
func (r RoleLeaseRead) InstanceMissing() bool {
	return r.Lease == LeaseHeld && r.ClientInstanceID == ""
}

// leaseFields is every field after lease, each of which a held lease may carry.
var leaseFields = []string{"holder", "client_instance_id", "instance_missing", "holder_state", "holder_generation", "holder_epoch", "serving_side"}

// validRole reports whether role is a role RoleMailboxSubject takes: one subject token whose
// mailbox subject, under the project-less token, is within SubjectMaxBytes.
func validRole(role string) bool {
	_, err := RoleMailboxSubject(noProject, role)
	return err == nil
}

// appendRoleLeaseRead appends the text of r, writing the fields of r's lease kind alone.
func appendRoleLeaseRead(dst []byte, r RoleLeaseRead) []byte {
	dst = fmt.Appendf(dst, `{"protocol":%d,"role":`, RoleLeaseReadProtocol)
	dst = appendJSONString(dst, r.Role)
	dst = append(dst, `,"lease":`...)
	dst = appendJSONString(dst, string(r.Lease))
	if r.Lease == LeaseHeld {
		dst = append(dst, `,"holder":`...)
		dst = appendJSONString(dst, r.Holder)
		if r.InstanceMissing() {
			dst = append(dst, `,"instance_missing":true`...)
		} else {
			dst = append(dst, `,"client_instance_id":`...)
			dst = appendJSONString(dst, r.ClientInstanceID)
		}
		dst = append(dst, `,"holder_state":`...)
		dst = appendJSONString(dst, string(r.HolderState))
	}
	if r.Lease == LeaseHeld || r.Lease == LeaseVacant {
		dst = fmt.Appendf(dst, `,"holder_generation":%d,"holder_epoch":%d,"serving_side":`, r.HolderGeneration, r.HolderEpoch)
		dst = appendJSONString(dst, string(r.ServingSide))
	}
	return append(dst, '}')
}

// EncodeRoleLeaseRead is the JSON text of r, which DecodeRoleLeaseRead takes back. It refuses a
// read the decoder refuses and one that sets a field its lease kind does not carry, which the text
// could not hold.
func EncodeRoleLeaseRead(r RoleLeaseRead) ([]byte, error) {
	raw := appendRoleLeaseRead(nil, r)
	read, err := DecodeRoleLeaseRead(raw)
	if err != nil {
		return nil, err
	}
	if read != r {
		return nil, fmt.Errorf("native: a %s lease read sets a field its lease does not carry: %+v", r.Lease, r)
	}
	return raw, nil
}

// DecodeRoleLeaseRead reads a lease read, refusing one the library must not act on: text
// checkJSONText refuses, not a JSON object, another protocol, an unknown lease kind, holder state
// or serving side, a missing, unknown or malformed field, a field of another lease kind, a role
// validRole refuses, a holder that is no session id, a held lease with both or neither of
// client_instance_id and instance_missing true, a client instance id the presence record refuses
// or that is empty, and any text but the one EncodeRoleLeaseRead writes for what it holds.
func DecodeRoleLeaseRead(data []byte) (RoleLeaseRead, error) {
	r := readRecord("role lease read", data, 0)
	r.protocol(RoleLeaseReadProtocol)
	read := RoleLeaseRead{Role: r.matching("role", validRole, "a role")}
	if r.decode("lease", &read.Lease, "a string") && !slices.Contains(leaseKinds, read.Lease) {
		r.fail("lease %q is no lease kind", read.Lease)
	}
	if err := r.failed(); err != nil {
		return RoleLeaseRead{}, err
	}
	// required is the fields after lease that the lease's kind carries, and optional the two of
	// which a held lease carries one.
	var required, optional []string
	switch read.Lease {
	case LeaseHeld:
		required = []string{"holder", "holder_state", "holder_generation", "holder_epoch", "serving_side"}
		optional = []string{"client_instance_id", "instance_missing"}
	case LeaseVacant:
		required = []string{"holder_generation", "holder_epoch", "serving_side"}
	}
	for _, key := range leaseFields {
		if r.has(key) && !slices.Contains(required, key) && !slices.Contains(optional, key) {
			r.fail("lease %s carries %s", read.Lease, key)
		}
	}
	r.keys(append([]string{"protocol", "role", "lease"}, required...), optional...)
	if read.Lease == LeaseHeld {
		read.Holder = r.session("holder")
		switch hasID, missing := r.has("client_instance_id"), r.has("instance_missing"); {
		case hasID == missing:
			r.fail("a held lease carries exactly one of client_instance_id and instance_missing")
		case hasID:
			read.ClientInstanceID = r.text("client_instance_id", PresenceClientInstanceIDMaxBytes, true)
		case !r.boolean("instance_missing") && r.failed() == nil:
			r.fail("instance_missing is false")
		}
		if r.decode("holder_state", &read.HolderState, "a string") && !slices.Contains(holderStates, read.HolderState) {
			r.fail("holder_state %q is no holder state", read.HolderState)
		}
	}
	if read.Lease != LeaseNoLease {
		read.HolderGeneration = r.integer("holder_generation", JSONSequenceMax)
		read.HolderEpoch = r.integer("holder_epoch", JSONSequenceMax)
		if r.decode("serving_side", &read.ServingSide, "a string") && !slices.Contains(servingSides, read.ServingSide) {
			r.fail("serving_side %q is no serving side", read.ServingSide)
		}
	}
	if r.failed() == nil && !bytes.Equal(appendRoleLeaseRead(make([]byte, 0, len(data)), read), data) {
		r.fail(notCanonical)
	}
	if err := r.failed(); err != nil {
		return RoleLeaseRead{}, err
	}
	return read, nil
}
