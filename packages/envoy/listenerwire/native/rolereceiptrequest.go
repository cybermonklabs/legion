package native

import (
	"bytes"
	"fmt"
	"regexp"
)

// The body a role holder sends the role service for one receipt, on
// envoy.roles.v1.receipt.session.<sid>.<ctx>, is one JSON object, fields in this order: protocol;
// role and project, each a token RoleMailboxSubject(project, role) takes, which names the mailbox
// the message is in; receipt_seq, the message's sequence in that mailbox, from 1, which the role
// receipt answer echoes; then holder_generation and holder_epoch, the epoch pair of the lease the
// holder holds, an ordered pair of the holder generation and then a count. The role service checks
// the receipt against the lease's pair and refuses one at another pair (ReceiptRefusalOtherPair),
// and a receipt moves the position of its one message's project. A number is a whole number from 0
// to JSONSequenceMax (WholeNumber).
//
// A receipt with no more fields is a handled receipt: the host handled the message. A refusal
// receipt carries refusal last: the holder's library refused the message permanently, as one the
// host must never see (a copy of the daemon's agent-input family, which a role mailbox never holds
// by right, or a body that is no envelope), and refusal says why: reason, one lowercase word such
// as AgentInputRefused, then detail, text a person reads such as an agent-input refusal's case,
// which a refusal with nothing more to say leaves out. The role service stores the dead-letter
// record, moves the project's position past the message in one compare-and-set on the lease, and
// answers as it answers any receipt. A refused role message goes to the role service and not to
// catch-up's dead-letter intake because only the role service moves a role mailbox's position:
// catch-up could store the record, but the mailbox would stop at the message.
//
// The codecs of the role service's wire and of the token answer (this file, leaseread.go and
// tokenanswer.go) write one text for each value, their strings as AppendJSONString writes them. A
// decoder reads the fields, writes them again and takes the text only when it is what it wrote, so
// white space, another field order, a field twice, an unknown field, a field of another lease
// result and an escape the writer does not write are each refused, in both languages alike, and
// one value has one text.
//
// The TypeScript twin is packages/contracts/src/envoy-native-roles.ts, and both run
// fixtures/envoy-native/role-receipt-request.json.

// RoleReceiptRefusal is why a refusal receipt's message was refused, in a dead letter's bounds:
// Reason, one lowercase word of at most RoleReceiptRefusalReasonMaxBytes, and Detail, text of at
// most RoleReceiptRefusalDetailMaxBytes UTF-8 bytes with no control character, "" for a refusal
// with nothing more to say, whose text leaves detail out.
type RoleReceiptRefusal struct {
	Reason string
	Detail string
}

// RoleReceiptRequest is a role receipt request: the one message it names, by its role mailbox and
// its sequence there, the lease's epoch pair its holder holds, and for a refusal receipt why the
// message was refused.
type RoleReceiptRequest struct {
	Role             string
	Project          string
	ReceiptSeq       uint64
	HolderGeneration uint64
	HolderEpoch      uint64
	// Refusal is set for a refusal receipt, nil for a handled one.
	Refusal *RoleReceiptRefusal
}

// MailboxSubject is the role mailbox the receipt's message is in (RoleMailboxSubject).
func (r RoleReceiptRequest) MailboxSubject() (string, error) {
	return RoleMailboxSubject(r.Project, r.Role)
}

// Equal reports whether r and o are one request: each field alike, the refusal compared by its
// reason and detail rather than by its pointer.
func (r RoleReceiptRequest) Equal(o RoleReceiptRequest) bool {
	if (r.Refusal == nil) != (o.Refusal == nil) || (r.Refusal != nil && *r.Refusal != *o.Refusal) {
		return false
	}
	r.Refusal, o.Refusal = nil, nil
	return r == o
}

// appendRoleReceiptRequest appends the text of r, whatever its values.
func appendRoleReceiptRequest(dst []byte, r RoleReceiptRequest) []byte {
	dst = fmt.Appendf(dst, `{"protocol":%d,"role":`, RoleReceiptRequestProtocol)
	dst = AppendJSONString(dst, r.Role)
	dst = append(dst, `,"project":`...)
	dst = AppendJSONString(dst, r.Project)
	dst = fmt.Appendf(dst, `,"receipt_seq":%d,"holder_generation":%d,"holder_epoch":%d`, r.ReceiptSeq, r.HolderGeneration, r.HolderEpoch)
	if f := r.Refusal; f != nil {
		dst = append(dst, `,"refusal":{"reason":`...)
		dst = AppendJSONString(dst, f.Reason)
		if f.Detail != "" {
			dst = append(dst, `,"detail":`...)
			dst = AppendJSONString(dst, f.Detail)
		}
		dst = append(dst, '}')
	}
	return append(dst, '}')
}

// EncodeRoleReceiptRequest is the JSON text of r, which DecodeRoleReceiptRequest takes back. It
// refuses a request the decoder refuses, so no holder sends one the role service cannot read.
func EncodeRoleReceiptRequest(r RoleReceiptRequest) ([]byte, error) {
	raw := appendRoleReceiptRequest(nil, r)
	if _, err := DecodeRoleReceiptRequest(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeRoleReceiptRequest reads a role receipt request, refusing one the role service must not
// act on: text CheckJSONText refuses, not a JSON object, another protocol, a missing, unknown or
// malformed field, a role or project RoleMailboxSubject refuses, a receipt_seq of 0, a refusal
// readRefusal refuses, and any text but the one EncodeRoleReceiptRequest writes for what it holds.
func DecodeRoleReceiptRequest(data []byte) (RoleReceiptRequest, error) {
	r := readRecord("role receipt request", data, 0)
	r.keys([]string{"protocol", "role", "project", "receipt_seq", "holder_generation", "holder_epoch"}, "refusal")
	r.protocol(RoleReceiptRequestProtocol)
	var req RoleReceiptRequest
	if r.decode("role", &req.Role, "a string") && r.decode("project", &req.Project, "a string") {
		if _, err := req.MailboxSubject(); err != nil {
			r.fail("role %q and project %q name no role mailbox", req.Role, req.Project)
		}
	}
	req.ReceiptSeq = r.integer("receipt_seq", JSONSequenceMax)
	if r.failed() == nil && req.ReceiptSeq == 0 {
		r.fail("receipt_seq is 0")
	}
	req.HolderGeneration = r.integer("holder_generation", JSONSequenceMax)
	req.HolderEpoch = r.integer("holder_epoch", JSONSequenceMax)
	if r.failed() == nil && r.has("refusal") {
		req.Refusal = readRefusal(r)
	}
	if r.failed() == nil && !bytes.Equal(appendRoleReceiptRequest(make([]byte, 0, len(data)), req), data) {
		r.fail(notCanonical)
	}
	if err := r.failed(); err != nil {
		return RoleReceiptRequest{}, err
	}
	return req, nil
}

// refusalReasonPattern is a refusal receipt's reason: one lowercase ASCII word, the rule of a dead
// letter's reason, which the TypeScript twin's REFUSAL_REASON restates. Its bound is
// RoleReceiptRefusalReasonMaxBytes, not a catch-up verb's.
var refusalReasonPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// readRefusal reads the refusal of r's request, refusing one that is no object, a field outside
// reason and detail, a reason that is no lowercase word (refusalReasonPattern) or is past
// RoleReceiptRefusalReasonMaxBytes, and a detail that is empty, holds a control character or is
// past RoleReceiptRefusalDetailMaxBytes.
func readRefusal(r *recordReader) *RoleReceiptRefusal {
	f := r.object("refusal", r.fields["refusal"])
	f.keys([]string{"reason"}, "detail")
	refusal := &RoleReceiptRefusal{Reason: f.matching("reason", func(reason string) bool {
		return len(reason) <= RoleReceiptRefusalReasonMaxBytes && refusalReasonPattern.MatchString(reason)
	}, "one lowercase word")}
	if f.has("detail") {
		refusal.Detail = f.text("detail", RoleReceiptRefusalDetailMaxBytes, true)
	}
	return refusal
}
