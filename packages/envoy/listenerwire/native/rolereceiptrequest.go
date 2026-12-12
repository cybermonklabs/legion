package native

import (
	"bytes"
	"fmt"
)

// The body a role holder sends the role service for one receipt, on
// envoy.roles.v1.receipt.session.<sid>.<ctx>, is one JSON object, fields in this order: protocol;
// role and project, each a token RoleMailboxSubject(project, role) takes, which names the mailbox
// the message is in; receipt_seq, the message's sequence in that mailbox, from 1, which the role
// receipt answer echoes; then holder_generation and holder_epoch, the epoch pair of the lease the
// holder holds, an ordered pair of the holder generation and then a count. The role service checks
// the receipt against the lease's pair and refuses one at another pair (ReceiptRefusalOtherPair),
// and a receipt moves the position of its one message's project. A number is a whole number from 0
// to JSONSequenceMax (wholeNumber).
//
// The codecs of the role service's wire and of the token answer (this file, leaseread.go and
// tokenanswer.go) write one text for each value, their strings as appendJSONString writes them. A
// decoder reads the fields, writes them again and takes the text only when it is what it wrote, so
// white space, another field order, a field twice, an unknown field, a field of another lease kind
// and an escape the writer does not write are each refused, in both languages alike, and one value
// has one text.
//
// The TypeScript twin is packages/contracts/src/envoy-native-roles.ts, and both run
// fixtures/envoy-native/role-receipt-request.json.

// RoleReceiptRequest is a role receipt request: the one message it names, by its role mailbox and
// its sequence there, and the lease's epoch pair its holder holds.
type RoleReceiptRequest struct {
	Role             string
	Project          string
	ReceiptSeq       uint64
	HolderGeneration uint64
	HolderEpoch      uint64
}

// MailboxSubject is the role mailbox the receipt's message is in (RoleMailboxSubject).
func (r RoleReceiptRequest) MailboxSubject() (string, error) {
	return RoleMailboxSubject(r.Project, r.Role)
}

// notCanonical is the refusal of text whose fields a decoder read but which is not the text its
// writer gives them.
const notCanonical = "not the one text of what it holds"

// appendRoleReceiptRequest appends the text of r, whatever its values.
func appendRoleReceiptRequest(dst []byte, r RoleReceiptRequest) []byte {
	dst = fmt.Appendf(dst, `{"protocol":%d,"role":`, RoleReceiptRequestProtocol)
	dst = appendJSONString(dst, r.Role)
	dst = append(dst, `,"project":`...)
	dst = appendJSONString(dst, r.Project)
	return fmt.Appendf(dst, `,"receipt_seq":%d,"holder_generation":%d,"holder_epoch":%d}`, r.ReceiptSeq, r.HolderGeneration, r.HolderEpoch)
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
// act on: text checkJSONText refuses, not a JSON object, another protocol, a missing, unknown or
// malformed field, a role or project RoleMailboxSubject refuses, a receipt_seq of 0, and any text
// but the one EncodeRoleReceiptRequest writes for what it holds.
func DecodeRoleReceiptRequest(data []byte) (RoleReceiptRequest, error) {
	r := readRecord("role receipt request", data, 0)
	r.keys([]string{"protocol", "role", "project", "receipt_seq", "holder_generation", "holder_epoch"})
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
	if r.failed() == nil && !bytes.Equal(appendRoleReceiptRequest(make([]byte, 0, len(data)), req), data) {
		r.fail(notCanonical)
	}
	if err := r.failed(); err != nil {
		return RoleReceiptRequest{}, err
	}
	return req, nil
}
