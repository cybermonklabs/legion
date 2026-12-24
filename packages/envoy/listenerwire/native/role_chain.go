package native

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

type RoleChainRequest struct {
	Kind         string
	Session      string
	Continuation string
	Role         string
	Subject      string
}

type RoleChainRow struct {
	Successor    string
	Predecessor  string
	EffectiveEnd time.Time
	State        string
}

type RoleChainAnswer struct {
	Outcome      string
	Rows         []RoleChainRow
	Continuation string
	StreamID     string
	Sequence     uint64
	RetryAfterMs uint64
	Reason       string
}

type RoleChainRequestError struct {
	Reason string
	Err    error
}

func (e *RoleChainRequestError) Error() string {
	return fmt.Sprintf("%v (%s)", e.Err, e.Reason)
}

func (e *RoleChainRequestError) Unwrap() error { return e.Err }

var roleChainRequestFields = map[string][]string{
	RoleChainKindChain:          {"protocol", "kind", "session", "continuation"},
	RoleChainKindSweepWatermark: {"protocol", "kind", "role", "subject"},
}

var roleChainOutcomeFields = map[string][]string{
	RoleChainOutcomePage:        {"rows", "continuation"},
	RoleChainOutcomeRestart:     nil,
	RoleChainOutcomeWatermark:   {"stream_id", "sequence"},
	RoleChainOutcomeUnavailable: {"retry_after_ms"},
	RoleChainOutcomeRefused:     {"reason"},
}

type roleChainField struct {
	name  string
	given bool
}

func roleChainFieldBeside(what, form string, named []string, fields []roleChainField) error {
	for _, field := range fields {
		if field.given && !slices.Contains(named, field.name) {
			return fmt.Errorf("native: role chain %s: %s beside %s", what, field.name, form)
		}
	}
	return nil
}

const roleChainRowBlank = `{"successor":"","predecessor":"","effective_end":"","state":""}`

func (r *recordReader) roleChainContinuation() string {
	if r.failed() != nil || isJSONNull(r.fields["continuation"]) {
		return ""
	}
	return r.matching("continuation", roleChainContinuationPattern.MatchString, "a continuation")
}

func appendRoleChainContinuation(out []byte, continuation string) []byte {
	if continuation == "" {
		return append(out, "null"...)
	}
	return appendJSONString(out, continuation)
}

func roleMailboxOf(subject, role string) bool {
	project, _, _ := strings.Cut(strings.TrimPrefix(subject, RoleMailboxPrefix), ".")
	built, err := RoleMailboxSubject(project, role)
	return err == nil && built == subject
}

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
	r.keys(roleChainRequestFields[kind])
	request := RoleChainRequest{Kind: kind}
	switch kind {
	case RoleChainKindChain:
		request.Session, request.Continuation = r.session("session"), r.roleChainContinuation()
	case RoleChainKindSweepWatermark:
		request.Role = r.matching("role", ValidSubjectToken, "one subject token")
		request.Subject = r.matching("subject", func(subject string) bool { return roleMailboxOf(subject, request.Role) }, "a role mailbox subject of its role")
	}
	if err := r.failed(); err != nil {
		return refuse(RoleChainRefusalMalformed, err)
	}
	return request, nil
}

func EncodeRoleChainRequest(req RoleChainRequest) ([]byte, error) {
	fields, ok := roleChainRequestFields[req.Kind]
	if !ok {
		return nil, fmt.Errorf("native: role chain request: kind %q", req.Kind)
	}
	if err := roleChainFieldBeside("request", req.Kind, fields, []roleChainField{
		{"session", req.Session != ""},
		{"continuation", req.Continuation != ""},
		{"role", req.Role != ""},
		{"subject", req.Subject != ""},
	}); err != nil {
		return nil, err
	}
	out := strconv.AppendInt([]byte(`{"protocol":`), RoleChainProtocol, 10)
	out = appendJSONString(append(out, `,"kind":`...), req.Kind)
	switch req.Kind {
	case RoleChainKindChain:
		out = appendJSONString(append(out, `,"session":`...), req.Session)
		out = appendRoleChainContinuation(append(out, `,"continuation":`...), req.Continuation)
	case RoleChainKindSweepWatermark:
		out = appendJSONString(append(out, `,"role":`...), req.Role)
		out = appendJSONString(append(out, `,"subject":`...), req.Subject)
	}
	out = append(out, '}')
	if _, err := DecodeRoleChainRequest(out); err != nil {
		return nil, err
	}
	return out, nil
}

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

func checkRoleChainPage(r *recordReader, a RoleChainAnswer, req RoleChainRequest) {
	switch {
	case req.Kind != RoleChainKindChain:
		r.fail("a page answers no chain request")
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
			if req.Kind != RoleChainKindChain || req.Continuation == "" {
				r.fail("a restart answers no continued request")
			}
		case RoleChainOutcomeWatermark:
			if req.Kind != RoleChainKindSweepWatermark {
				r.fail("a watermark answers no sweep_watermark request")
			}
			answer.StreamID = r.matching("stream_id", isRandomID, "32 lowercase hexadecimal characters")
			answer.Sequence = r.integer("sequence", JSONSequenceMax)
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

func EncodeRoleChainAnswer(a RoleChainAnswer, req RoleChainRequest) ([]byte, error) {
	fields, ok := roleChainOutcomeFields[a.Outcome]
	if !ok {
		return nil, fmt.Errorf("native: role chain answer: unknown outcome %q", a.Outcome)
	}
	if err := roleChainFieldBeside("answer", a.Outcome, fields, []roleChainField{
		{"rows", len(a.Rows) != 0},
		{"continuation", a.Continuation != ""},
		{"stream_id", a.StreamID != ""},
		{"sequence", a.Sequence != 0},
		{"retry_after_ms", a.RetryAfterMs != 0},
		{"reason", a.Reason != ""},
	}); err != nil {
		return nil, err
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
	case RoleChainOutcomeWatermark:
		out = appendJSONString(append(out, `,"stream_id":`...), a.StreamID)
		out = strconv.AppendUint(append(out, `,"sequence":`...), a.Sequence, 10)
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
