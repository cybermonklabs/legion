package native

import (
	"bytes"
	"fmt"
	"slices"
)

// The request of envoy.roles.v1.read.<kind>.<caller> is one JSON object: protocol, then role and
// project, the tokens RoleMailboxSubject(project, role) takes. The caller is the one the subject
// names, never a field of the body.
//
// Its answer is one JSON object: protocol, then result:
//   - LeaseResultLease: holder, holder_generation, holder_epoch and serving_side. holder is null
//     for a vacant lease, which a release leaves with no holder and with its epoch pair, the count
//     raised. Otherwise it is an object of the holder's session (ValidNativeSessionID), its
//     client_instance_id, the client instance its presence names, and its holder_state. A
//     session's connections that sent no instance id are one holder of their own, whose
//     client_instance_id is "": the field is there either way. Held or vacant, holder_generation
//     is from 1: 0 is what a role service that leaves it unset writes;
//   - LeaseResultNoLease: nothing more.
//
// A number is a whole number up to JSONSequenceMax, from 1 for holder_generation and from 0 for
// every other number, and each decoder takes only the text its encoder writes, so one value has
// one text. The TypeScript twins are in packages/contracts/src/envoy-native-roles.ts, and both run
// fixtures/envoy-native/role-lease-read.json.

// RoleLeaseReadRequest is a lease read's request: the role mailbox whose role's lease the caller
// reads.
type RoleLeaseReadRequest struct {
	Role    string
	Project string
}

// MailboxSubject is the role mailbox the request names (RoleMailboxSubject).
func (r RoleLeaseReadRequest) MailboxSubject() (string, error) {
	return RoleMailboxSubject(r.Project, r.Role)
}

// appendRoleLeaseReadRequest appends the text of r, whatever its values.
func appendRoleLeaseReadRequest(dst []byte, r RoleLeaseReadRequest) []byte {
	dst = fmt.Appendf(dst, `{"protocol":%d,"role":`, RoleLeaseReadProtocol)
	dst = appendJSONString(dst, r.Role)
	dst = append(dst, `,"project":`...)
	dst = appendJSONString(dst, r.Project)
	return append(dst, '}')
}

// EncodeRoleLeaseReadRequest is the JSON text of r, which DecodeRoleLeaseReadRequest takes back.
// It refuses a request the decoder refuses.
func EncodeRoleLeaseReadRequest(r RoleLeaseReadRequest) ([]byte, error) {
	raw := appendRoleLeaseReadRequest(nil, r)
	if _, err := DecodeRoleLeaseReadRequest(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeRoleLeaseReadRequest reads a lease read's request, refusing one the role service must not
// act on: text checkJSONText refuses, not a JSON object, another protocol, a missing, unknown or
// malformed field, a role or project RoleMailboxSubject refuses, and any text but the one
// EncodeRoleLeaseReadRequest writes for what it holds.
func DecodeRoleLeaseReadRequest(data []byte) (RoleLeaseReadRequest, error) {
	r := readRecord("role lease read request", data, 0)
	r.keys([]string{"protocol", "role", "project"})
	r.protocol(RoleLeaseReadProtocol)
	var req RoleLeaseReadRequest
	if r.decode("role", &req.Role, "a string") && r.decode("project", &req.Project, "a string") {
		if _, err := req.MailboxSubject(); err != nil {
			r.fail("role %q and project %q name no role mailbox", req.Role, req.Project)
		}
	}
	if r.failed() == nil && !bytes.Equal(appendRoleLeaseReadRequest(make([]byte, 0, len(data)), req), data) {
		r.fail(notWrittenText)
	}
	if err := r.failed(); err != nil {
		return RoleLeaseReadRequest{}, err
	}
	return req, nil
}

// RoleLeaseHolder is a held lease's holder: its session, the client instance its presence names
// ("" for the session's connections that sent no instance id), and its session's state.
type RoleLeaseHolder struct {
	Session          string
	ClientInstanceID string
	HolderState      HolderState
}

// RoleLeaseRead is a decoded lease read. A LeaseResultLease read sets the epoch pair and the
// serving side, and Holder for a held lease, nil for a vacant one; a LeaseResultNoLease read sets
// none of them.
type RoleLeaseRead struct {
	Result           LeaseResult
	Holder           *RoleLeaseHolder
	HolderGeneration uint64
	HolderEpoch      uint64
	ServingSide      ServingSide
}

// Equal reports whether r and o are one read: each field alike, the holder compared by its fields
// rather than by its pointer.
func (r RoleLeaseRead) Equal(o RoleLeaseRead) bool {
	if (r.Holder == nil) != (o.Holder == nil) || (r.Holder != nil && *r.Holder != *o.Holder) {
		return false
	}
	r.Holder, o.Holder = nil, nil
	return r == o
}

// appendRoleLeaseRead appends the text of r, writing the fields of r's result alone.
func appendRoleLeaseRead(dst []byte, r RoleLeaseRead) []byte {
	dst = fmt.Appendf(dst, `{"protocol":%d,"result":`, RoleLeaseReadProtocol)
	dst = appendJSONString(dst, string(r.Result))
	if r.Result != LeaseResultLease {
		return append(dst, '}')
	}
	dst = append(dst, `,"holder":`...)
	if h := r.Holder; h == nil {
		dst = append(dst, "null"...)
	} else {
		dst = append(dst, `{"session":`...)
		dst = appendJSONString(dst, h.Session)
		dst = append(dst, `,"client_instance_id":`...)
		dst = appendJSONString(dst, h.ClientInstanceID)
		dst = append(dst, `,"holder_state":`...)
		dst = appendJSONString(dst, string(h.HolderState))
		dst = append(dst, '}')
	}
	dst = fmt.Appendf(dst, `,"holder_generation":%d,"holder_epoch":%d,"serving_side":`, r.HolderGeneration, r.HolderEpoch)
	dst = appendJSONString(dst, string(r.ServingSide))
	return append(dst, '}')
}

// EncodeRoleLeaseRead is the JSON text of r, which DecodeRoleLeaseRead takes back. It refuses a
// read the decoder refuses and one that sets a field its result does not carry, which the text
// could not hold.
func EncodeRoleLeaseRead(r RoleLeaseRead) ([]byte, error) {
	raw := appendRoleLeaseRead(nil, r)
	read, err := DecodeRoleLeaseRead(raw)
	if err != nil {
		return nil, err
	}
	if !read.Equal(r) {
		return nil, fmt.Errorf("native: a %s lease read sets a field its result does not carry: %+v", r.Result, r)
	}
	return raw, nil
}

// DecodeRoleLeaseRead reads a lease read, refusing one the library must not act on: text
// checkJSONText refuses, not a JSON object, another protocol, an unknown result, holder state or
// serving side, a missing, unknown or malformed field (a holder's client_instance_id among them),
// a no_lease answer that carries a holder, an epoch pair or a serving side, a holder whose session
// is no session id, a client instance id the presence record refuses, and any text but the one
// EncodeRoleLeaseRead writes for what it holds.
func DecodeRoleLeaseRead(data []byte) (RoleLeaseRead, error) {
	r := readRecord("role lease read", data, 0)
	r.protocol(RoleLeaseReadProtocol)
	var read RoleLeaseRead
	if r.decode("result", &read.Result, "a string") && !slices.Contains(leaseResults, read.Result) {
		r.fail("result %q is no lease result", read.Result)
	}
	if err := r.failed(); err != nil {
		return RoleLeaseRead{}, err
	}
	if read.Result == LeaseResultNoLease {
		r.keys([]string{"protocol", "result"})
	} else {
		r.keys([]string{"protocol", "result", "holder", "holder_generation", "holder_epoch", "serving_side"})
		if r.failed() == nil && !isJSONNull(r.fields["holder"]) {
			read.Holder = readHolder(r)
		}
		read.HolderGeneration = r.integerWithin("holder_generation", 1, JSONSequenceMax)
		read.HolderEpoch = r.integer("holder_epoch", JSONSequenceMax)
		if r.decode("serving_side", &read.ServingSide, "a string") && !slices.Contains(servingSides, read.ServingSide) {
			r.fail("serving_side %q is no serving side", read.ServingSide)
		}
	}
	if r.failed() == nil && !bytes.Equal(appendRoleLeaseRead(make([]byte, 0, len(data)), read), data) {
		r.fail(notWrittenText)
	}
	if err := r.failed(); err != nil {
		return RoleLeaseRead{}, err
	}
	return read, nil
}

// readHolder reads the holder of r's lease: an object of exactly session, client_instance_id and
// holder_state, whose client_instance_id is the presence record's text (no control character, at
// most PresenceClientInstanceIDMaxBytes), "" included.
func readHolder(r *recordReader) *RoleLeaseHolder {
	h := r.object("holder", r.fields["holder"])
	h.keys([]string{"session", "client_instance_id", "holder_state"})
	holder := &RoleLeaseHolder{Session: h.session("session")}
	holder.ClientInstanceID = h.text("client_instance_id", PresenceClientInstanceIDMaxBytes, false)
	if h.decode("holder_state", &holder.HolderState, "a string") && !slices.Contains(holderStates, holder.HolderState) {
		h.fail("holder_state %q is no holder state", holder.HolderState)
	}
	return holder
}
