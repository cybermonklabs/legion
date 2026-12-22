package native

import (
	"fmt"
	"slices"
	"strconv"
	"time"
)

// The role service's chain endpoint: the request a caller sends on RoleChainSubject, and the
// answer, with their codecs, the size of a row and the rows a page takes.
//
// The request is one JSON object, fields in this order: protocol, kind, then the fields of its
// kind. The chain kind's are session, the successor whose predecessors the walk reads, and
// continuation, the opaque token of the page before, null on the first page. The decoder gives one
// result, in this order: RoleChainRefusalMalformed for a body that is not one JSON object within
// RoleChainRequestMaxBytes or whose protocol is missing or not a whole number;
// RoleChainRefusalUnknownProtocol for a protocol other than RoleChainProtocol;
// RoleChainRefusalMalformed for a kind that is missing or not a string; RoleChainRefusalUnknownKind
// for a kind this version does not know; then RoleChainRefusalMalformed for a field of the kind
// that is missing, unknown or breaks its rule. So a service of this version tells a later protocol
// or kind apart from a bad request by protocol and kind alone, whatever the rest of the body holds.
//
// The answer is one JSON object, protocol then outcome, then the fields of its outcome: page with
// rows and continuation, restart with none, unavailable with retry_after_ms, and refused with
// reason. Its decoder reads the fields of its outcome and no other field, so the service can add a
// field no reader needs, and keeps a refusal of a reason it does not know a refusal; its encoder
// writes only this version's reasons.
//
// The TypeScript twin is packages/contracts/src/envoy-native-role-chain.ts, and both run
// fixtures/envoy-native/role-chain.json.

// RoleChainRequest is a decoded chain request. Continuation is empty on the first page, which the
// wire writes as null; no continuation of a later page is empty. A request with no Session, the
// zero request among them, is no request: the answer codec takes it for an answer to a body the
// service could not decode.
type RoleChainRequest struct {
	// Kind is RoleChainKindChain.
	Kind         string
	Session      string
	Continuation string
}

// RoleChainRow is one link of a chain, from a successor back to its predecessor. EffectiveEnd is
// the link's end, written as Nats-Time-Stamp is, so that a reader compares it with a copy's stored
// time exactly.
type RoleChainRow struct {
	Successor    string
	Predecessor  string
	EffectiveEnd time.Time
	// State is RoleChainStateLive, RoleChainStateUnresponsive or RoleChainStateGone.
	State string
}

// RoleChainAnswer is a decoded answer. Rows and Continuation are set for a page, which is the last
// page where Continuation is empty, RetryAfterMs for unavailable and Reason for refused; restart
// sets none.
type RoleChainAnswer struct {
	// Outcome is one of the RoleChainOutcome constants.
	Outcome      string
	Rows         []RoleChainRow
	Continuation string
	RetryAfterMs uint64
	Reason       string
}

// RoleChainRequestError is a request DecodeRoleChainRequest refuses, with the reason the service
// answers it with.
type RoleChainRequestError struct {
	// Reason is one of the RoleChainRefusal constants.
	Reason string
	Err    error
}

func (e *RoleChainRequestError) Error() string {
	return fmt.Sprintf("%v (%s)", e.Err, e.Reason)
}

func (e *RoleChainRequestError) Unwrap() error { return e.Err }

// roleChainRequestFields are the fields of a chain request.
var roleChainRequestFields = []string{"protocol", "kind", "session", "continuation"}

// roleChainOutcomeFields are the fields each outcome writes.
var roleChainOutcomeFields = map[string][]string{
	RoleChainOutcomePage:        {"rows", "continuation"},
	RoleChainOutcomeRestart:     nil,
	RoleChainOutcomeUnavailable: {"retry_after_ms"},
	RoleChainOutcomeRefused:     {"reason"},
}

// roleChainRowBlank is a row's text with every value empty: a row of valid values adds their bytes
// alone, since no session id, Nats-Time-Stamp or state holds a character JSON escapes.
const roleChainRowBlank = `{"successor":"","predecessor":"","effective_end":"","state":""}`

// roleChainContinuation reads a continuation: null, read as empty, or one
// roleChainContinuationPattern takes.
func (r *recordReader) roleChainContinuation() string {
	if r.failed() != nil || isJSONNull(r.fields["continuation"]) {
		return ""
	}
	return r.matching("continuation", roleChainContinuationPattern.MatchString, "a continuation")
}

// appendRoleChainContinuation appends continuation as a JSON string, or null where it is empty.
func appendRoleChainContinuation(out []byte, continuation string) []byte {
	if continuation == "" {
		return append(out, "null"...)
	}
	return appendJSONString(out, continuation)
}

// DecodeRoleChainRequest reads a chain request, or refuses it with a *RoleChainRequestError.
func DecodeRoleChainRequest(raw []byte) (RoleChainRequest, error) {
	refuse := func(reason string, err error) (RoleChainRequest, error) {
		return RoleChainRequest{}, &RoleChainRequestError{Reason: reason, Err: err}
	}
	r := readRecord("role chain request", raw, RoleChainRequestMaxBytes)
	protocol := r.integer("protocol", JSONSequenceMax)
	if err := r.failed(); err != nil {
		return refuse(RoleChainRefusalMalformed, err)
	}
	if protocol != RoleChainProtocol {
		return refuse(RoleChainRefusalUnknownProtocol, fmt.Errorf("native: role chain request: protocol %d", protocol))
	}
	var kind string
	if !r.decode("kind", &kind, "a string") {
		return refuse(RoleChainRefusalMalformed, r.failed())
	}
	if !slices.Contains(roleChainKinds, kind) {
		return refuse(RoleChainRefusalUnknownKind, fmt.Errorf("native: role chain request: kind %q", kind))
	}
	r.keys(roleChainRequestFields)
	request := RoleChainRequest{Kind: kind, Session: r.session("session"), Continuation: r.roleChainContinuation()}
	if err := r.failed(); err != nil {
		return refuse(RoleChainRefusalMalformed, err)
	}
	return request, nil
}

// EncodeRoleChainRequest writes req, fields in this order: protocol, kind, session and
// continuation, refusing what DecodeRoleChainRequest refuses and a kind other than
// RoleChainKindChain, the empty one included.
func EncodeRoleChainRequest(req RoleChainRequest) ([]byte, error) {
	if req.Kind != RoleChainKindChain {
		return nil, fmt.Errorf("native: role chain request: kind %q", req.Kind)
	}
	out := strconv.AppendInt([]byte(`{"protocol":`), RoleChainProtocol, 10)
	out = appendJSONString(append(out, `,"kind":`...), req.Kind)
	out = appendJSONString(append(out, `,"session":`...), req.Session)
	out = append(appendRoleChainContinuation(append(out, `,"continuation":`...), req.Continuation), '}')
	if _, err := DecodeRoleChainRequest(out); err != nil {
		return nil, err
	}
	return out, nil
}

// roleChainRow reads the row value names, row i of a page.
func (r *recordReader) roleChainRow(i int, value []byte) RoleChainRow {
	row := r.object("row "+strconv.Itoa(i), value)
	out := RoleChainRow{Successor: row.session("successor"), Predecessor: row.session("predecessor")}
	var end string
	if row.decode("effective_end", &end, "a Nats-Time-Stamp") {
		var ok bool
		if out.EffectiveEnd, ok = ParseNatsTimeStamp(end); !ok {
			row.fail("effective_end is not a Nats-Time-Stamp")
		}
	}
	out.State = row.matching("state", func(state string) bool { return slices.Contains(roleChainStates, state) }, "a state")
	return out
}

// checkRoleChainPage refuses a page that cannot answer req: a page answers a request; a
// continuation needs a row; on a first page the first row's successor is the request's session;
// each other row's successor is the predecessor of the row before it; and the first row's
// successor and every predecessor are all different. The join to the page before stays with the
// walk.
func checkRoleChainPage(r *recordReader, a RoleChainAnswer, req RoleChainRequest) {
	switch {
	case req.Session == "":
		r.fail("a page answers no request")
		return
	case a.Continuation != "" && len(a.Rows) == 0:
		r.fail("a continuation beside no row")
		return
	}
	named := make(map[string]bool, len(a.Rows)+1)
	for i, row := range a.Rows {
		if i == 0 {
			if req.Continuation == "" && row.Successor != req.Session {
				r.fail("the first row's successor %s is not the request's session", row.Successor)
				return
			}
			named[row.Successor] = true
		} else if row.Successor != a.Rows[i-1].Predecessor {
			r.fail("row %d does not continue the row before it", i)
			return
		}
		if named[row.Predecessor] {
			r.fail("row %d names %s again", i, row.Predecessor)
			return
		}
		named[row.Predecessor] = true
	}
}

// DecodeRoleChainAnswer reads an answer to req, which is the zero request where the service answers
// a body it could not decode as a request, refusing one a caller must not act on: past
// RoleChainAnswerMaxBytes, not a JSON object, another protocol, an unknown outcome, a missing or
// malformed field of its outcome, a page that cannot answer req (checkRoleChainPage), or a restart
// that answers no continued request.
func DecodeRoleChainAnswer(raw []byte, req RoleChainRequest) (RoleChainAnswer, error) {
	r := readRecord("role chain answer", raw, RoleChainAnswerMaxBytes)
	if protocol := r.integer("protocol", JSONSequenceMax); r.failed() == nil && protocol != RoleChainProtocol {
		r.fail("unknown protocol version %d", protocol)
	}
	var answer RoleChainAnswer
	if r.decode("outcome", &answer.Outcome, "a string") && !slices.Contains(roleChainOutcomes, answer.Outcome) {
		r.fail("unknown outcome %q", answer.Outcome)
	}
	if r.failed() == nil {
		switch answer.Outcome {
		case RoleChainOutcomePage:
			values := r.array("rows")
			answer.Rows = make([]RoleChainRow, 0, len(values))
			for i, value := range values {
				answer.Rows = append(answer.Rows, r.roleChainRow(i, value))
			}
			answer.Continuation = r.roleChainContinuation()
			if r.failed() == nil {
				checkRoleChainPage(r, answer, req)
			}
		case RoleChainOutcomeRestart:
			if req.Session == "" || req.Continuation == "" {
				r.fail("a restart answers no continued request")
			}
		case RoleChainOutcomeUnavailable:
			if answer.RetryAfterMs = r.integer("retry_after_ms", JSONSequenceMax); r.failed() == nil && answer.RetryAfterMs < 1 {
				r.fail("retry_after_ms is 0")
			}
		case RoleChainOutcomeRefused:
			r.decode("reason", &answer.Reason, "a string")
		}
	}
	if err := r.failed(); err != nil {
		return RoleChainAnswer{}, err
	}
	return answer, nil
}

// appendRoleChainRow appends row's JSON text.
func appendRoleChainRow(out []byte, row RoleChainRow) ([]byte, error) {
	end, err := FormatNatsTimeStamp(row.EffectiveEnd)
	if err != nil {
		return nil, err
	}
	out = appendJSONString(append(out, `{"successor":`...), row.Successor)
	out = appendJSONString(append(out, `,"predecessor":`...), row.Predecessor)
	out = appendJSONString(append(out, `,"effective_end":`...), end)
	out = appendJSONString(append(out, `,"state":`...), row.State)
	return append(out, '}'), nil
}

// EncodeRoleChainAnswer writes a to req, protocol, outcome and the fields of a.Outcome, refusing
// what DecodeRoleChainAnswer refuses, an outcome outside the four, a field of another outcome that
// a sets, and a refusal of a reason this version does not know, so it drops nothing in silence.
func EncodeRoleChainAnswer(a RoleChainAnswer, req RoleChainRequest) ([]byte, error) {
	fields, ok := roleChainOutcomeFields[a.Outcome]
	if !ok {
		return nil, fmt.Errorf("native: role chain answer: unknown outcome %q", a.Outcome)
	}
	for _, extra := range []struct {
		field string
		given bool
	}{
		{"rows", len(a.Rows) != 0},
		{"continuation", a.Continuation != ""},
		{"retry_after_ms", a.RetryAfterMs != 0},
		{"reason", a.Reason != ""},
	} {
		if extra.given && !slices.Contains(fields, extra.field) {
			return nil, fmt.Errorf("native: role chain answer: %s beside %s", extra.field, a.Outcome)
		}
	}
	out := strconv.AppendInt([]byte(`{"protocol":`), RoleChainProtocol, 10)
	out = appendJSONString(append(out, `,"outcome":`...), a.Outcome)
	switch a.Outcome {
	case RoleChainOutcomePage:
		out = append(out, `,"rows":[`...)
		for i, row := range a.Rows {
			if i > 0 {
				out = append(out, ',')
			}
			var err error
			if out, err = appendRoleChainRow(out, row); err != nil {
				return nil, err
			}
		}
		out = appendRoleChainContinuation(append(out, `],"continuation":`...), a.Continuation)
	case RoleChainOutcomeUnavailable:
		out = strconv.AppendUint(append(out, `,"retry_after_ms":`...), a.RetryAfterMs, 10)
	case RoleChainOutcomeRefused:
		if !slices.Contains(roleChainRefusalReasons, a.Reason) {
			return nil, fmt.Errorf("native: role chain answer: unknown refusal %q", a.Reason)
		}
		out = appendJSONString(append(out, `,"reason":`...), a.Reason)
	}
	out = append(out, '}')
	if _, err := DecodeRoleChainAnswer(out, req); err != nil {
		return nil, err
	}
	return out, nil
}

// RoleChainRowBytes is the bytes row takes in a page, a valid row's alone.
func RoleChainRowBytes(row RoleChainRow) (int, error) {
	if !ValidNativeSessionID(row.Successor) || !ValidNativeSessionID(row.Predecessor) {
		return 0, fmt.Errorf("native: role chain row: a session id is not of the native path")
	}
	if !slices.Contains(roleChainStates, row.State) {
		return 0, fmt.Errorf("native: role chain row: unknown state %q", row.State)
	}
	end, err := FormatNatsTimeStamp(row.EffectiveEnd)
	if err != nil {
		return 0, err
	}
	return len(roleChainRowBlank) + len(row.Successor) + len(row.Predecessor) + len(end) + len(row.State), nil
}

// RoleChainPageTake is how many of the next rows, whose sizes are rowBytes (RoleChainRowBytes) in
// chain order, a page takes: it stops before the row that would carry the page past
// RoleChainAnswerMaxBytes, with the page's other fields counted at their longest and a comma
// between rows. So the service fills a page to the bound with no trial encoding, and answers a
// continuation at the first row it left.
func RoleChainPageTake(rowBytes []int) int {
	used, taken := RoleChainPageMetadataMaxBytes, 0
	for _, bytes := range rowBytes {
		next := used + bytes
		if taken > 0 {
			next++
		}
		if next > RoleChainAnswerMaxBytes {
			break
		}
		used, taken = next, taken+1
	}
	return taken
}
