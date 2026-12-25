package native

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

type PredecessorSeq struct {
	Session string
	LastSeq uint64
}

type ProgressReport []PredecessorSeq

type PredecessorMail bool

type InheritedReadRequest struct {
	Request  string
	Progress ProgressReport
	From     string
}

type InheritedReadAnswer struct {
	Request string
	Covered []PredecessorSeq
	Next    string
}

type PendingCatchupRequest struct {
	Kind    string
	Request string
	Covered []string
}

type FrameAcceptanceContext struct {
	Session       string
	RoleMailboxes []string
	Pending       *PendingCatchupRequest
}

type RoleCatchupRequest struct {
	Request   string
	Project   string
	Role      string
	Position  uint64
	MaxFrames int
	MaxBytes  int64
}

type RoleCatchupAnswer struct {
	Request         string
	Outcome         string
	RetryAfterMs    uint64
	MailboxStreamID string
	// LastSeq is the end of the range that the page read, its markers and its expired copies
	// included, so it can be above the page's last frame.
	LastSeq uint64
	// Frames is the number of frames, of any kind, that the service sent for this request: a stored
	// gap marker's frame counts, and a gap that Gaps names and no frame carried does not. Each ask has
	// a request id of its own, also one made again after a page that was not whole. A reader counts
	// the distinct sequences of the frames whose CatchupRequestID is Request, so that a late frame of
	// an earlier attempt never counts.
	Frames int
	Gaps   []FrameGap
}

func readPredecessorSeqs(r *recordReader, what string, raw json.RawMessage, least uint64) []PredecessorSeq {
	if r.failed() != nil {
		return nil
	}
	var values []json.RawMessage
	if IsJSONNull(raw) || json.Unmarshal(raw, &values) != nil {
		r.fail("%s is not a list", what)
		return nil
	}
	entries := make([]PredecessorSeq, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for i, value := range values {
		entry := r.object(what+" entry "+strconv.Itoa(i), value)
		entry.keys([]string{"session", "last_seq"})
		session := entry.session("session")
		lastSeq := entry.integer("last_seq", JSONSequenceMax)
		if r.failed() == nil && lastSeq < least {
			entry.fail("last_seq is not a whole number from %d to %d", least, uint64(JSONSequenceMax))
		}
		if _, named := seen[session]; named && r.failed() == nil {
			r.fail("%s names predecessor %s twice", what, session)
		}
		if r.failed() != nil {
			return nil
		}
		seen[session] = struct{}{}
		entries = append(entries, PredecessorSeq{Session: session, LastSeq: lastSeq})
	}
	return entries
}

func appendPredecessorSeqs(out []byte, entries []PredecessorSeq) ([]byte, error) {
	out = append(out, '[')
	var err error
	for i, entry := range entries {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, `{"session":`...)
		out = AppendJSONString(out, entry.Session)
		out = append(out, `,"last_seq":`...)
		if out, err = appendJSONSequence(out, entry.LastSeq); err != nil {
			return nil, err
		}
		out = append(out, '}')
	}
	return append(out, ']'), nil
}

func appendOptionalSession(out []byte, session string) []byte {
	if session == "" {
		return append(out, "null"...)
	}
	return AppendJSONString(out, session)
}

func (r *recordReader) optionalSession(key string) string {
	if r.failed() != nil || IsJSONNull(r.fields[key]) {
		return ""
	}
	return r.session(key)
}

func DecodeProgressReport(raw []byte) (ProgressReport, error) {
	r := &recordReader{what: "progress report", err: new(error)}
	if err := CheckJSONText(raw); err != nil {
		r.fail("%v", err)
	}
	report := readPredecessorSeqs(r, "the report", raw, 1)
	if err := r.failed(); err != nil {
		return nil, err
	}
	return report, nil
}

func EncodeProgressReport(report ProgressReport) ([]byte, error) {
	raw, err := appendPredecessorSeqs(nil, report)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeProgressReport(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func ProgressReportWithin(report ProgressReport, before *InheritedReadAnswer) bool {
	sent := make(map[string]uint64)
	if before != nil {
		for _, entry := range before.Covered {
			sent[entry.Session] = entry.LastSeq
		}
	}
	for _, entry := range report {
		last, ok := sent[entry.Session]
		if !ok || entry.LastSeq > last {
			return false
		}
	}
	return true
}

func DecodePredecessorMail(raw []byte) (PredecessorMail, error) {
	var value any
	if err := CheckJSONText(raw); err != nil {
		return false, fmt.Errorf("native: predecessor mail: %w", err)
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, fmt.Errorf("native: predecessor mail: not JSON: %w", err)
	}
	held, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("native: predecessor mail: %s is not true or false", raw)
	}
	return PredecessorMail(held), nil
}

func EncodePredecessorMail(held PredecessorMail) []byte {
	return strconv.AppendBool(nil, bool(held))
}

func appendFormHead(request string) []byte {
	out := append([]byte(`{"v":`), strconv.Itoa(CatchupFormVersion)...)
	out = append(out, `,"request":`...)
	return AppendJSONString(out, request)
}

func DecodeInheritedReadRequest(raw []byte) (InheritedReadRequest, error) {
	r := readRecord("inherited-read request", raw, 0)
	r.keys([]string{"v", "request", ProgressReportField, "from"})
	r.version(CatchupFormVersion)
	request := InheritedReadRequest{
		Request:  r.matching("request", isRandomID, "32 lowercase hexadecimal characters"),
		Progress: readPredecessorSeqs(r, ProgressReportField, r.fields[ProgressReportField], 1),
		From:     r.optionalSession("from"),
	}
	if err := r.failed(); err != nil {
		return InheritedReadRequest{}, err
	}
	return request, nil
}

func EncodeInheritedReadRequest(r InheritedReadRequest) ([]byte, error) {
	out := append(appendFormHead(r.Request), `,"`+ProgressReportField+`":`...)
	out, err := appendPredecessorSeqs(out, r.Progress)
	if err != nil {
		return nil, err
	}
	out = append(out, `,"from":`...)
	out = append(appendOptionalSession(out, r.From), '}')
	if _, err := DecodeInheritedReadRequest(out); err != nil {
		return nil, err
	}
	return out, nil
}

func DecodeInheritedReadAnswer(raw []byte) (InheritedReadAnswer, error) {
	r := readRecord("inherited-read answer", raw, 0)
	r.keys([]string{"v", "request", "covered", "next"})
	r.version(CatchupFormVersion)
	answer := InheritedReadAnswer{
		Request: r.matching("request", isRandomID, "32 lowercase hexadecimal characters"),
		Covered: readPredecessorSeqs(r, "covered", r.fields["covered"], 0),
		Next:    r.optionalSession("next"),
	}
	if r.failed() == nil && answer.Next != "" {
		switch {
		case len(answer.Covered) == 0:
			r.fail("next beside no covered predecessor")
		case slices.ContainsFunc(answer.Covered, func(entry PredecessorSeq) bool { return entry.Session == answer.Next }):
			r.fail("next %s is a covered predecessor", answer.Next)
		}
	}
	if err := r.failed(); err != nil {
		return InheritedReadAnswer{}, err
	}
	return answer, nil
}

func EncodeInheritedReadAnswer(a InheritedReadAnswer) ([]byte, error) {
	out := append(appendFormHead(a.Request), `,"covered":`...)
	out, err := appendPredecessorSeqs(out, a.Covered)
	if err != nil {
		return nil, err
	}
	out = append(out, `,"next":`...)
	out = append(appendOptionalSession(out, a.Next), '}')
	if _, err := DecodeInheritedReadAnswer(out); err != nil {
		return nil, err
	}
	return out, nil
}

var inheritedReadPageRequest = strings.Repeat("0", randomIDHexLength)

func InheritedReadPageTake(predecessors []PredecessorSeq, sourceLimit int64) (int, error) {
	budget, err := StoredReadPageBudgetBytes(sourceLimit)
	if err != nil {
		return 0, err
	}
	seen := make(map[string]struct{}, len(predecessors))
	for _, entry := range predecessors {
		if !ValidNativeSessionID(entry.Session) || entry.LastSeq > JSONSequenceMax {
			return 0, fmt.Errorf("native: inherited-read page: invalid predecessor entry")
		}
		if _, exists := seen[entry.Session]; exists {
			return 0, fmt.Errorf("native: inherited-read page: a predecessor is named twice")
		}
		seen[entry.Session] = struct{}{}
	}
	fits := func(taken int) (bool, error) {
		answer := InheritedReadAnswer{Request: inheritedReadPageRequest, Covered: predecessors[:taken]}
		if taken < len(predecessors) {
			answer.Next = predecessors[taken].Session
		}
		raw, err := EncodeInheritedReadAnswer(answer)
		return int64(len(raw)) <= budget, err
	}
	fitting, past := 0, len(predecessors)+1
	for taken := 1; taken < past; taken *= 2 {
		ok, err := fits(taken)
		if err != nil {
			return 0, err
		}
		if !ok {
			past = taken
			break
		}
		fitting = taken
	}
	for past-fitting > 1 {
		taken := fitting + (past-fitting)/2
		ok, err := fits(taken)
		if err != nil {
			return 0, err
		}
		if ok {
			fitting = taken
		} else {
			past = taken
		}
	}
	return fitting, nil
}

func BuildInheritedReadAnswer(request string, predecessors []PredecessorSeq, sourceLimit int64) (InheritedReadAnswer, error) {
	if !isRandomID(request) {
		return InheritedReadAnswer{}, fmt.Errorf("native: inherited-read answer: invalid request id")
	}
	taken, err := InheritedReadPageTake(predecessors, sourceLimit)
	if err != nil {
		return InheritedReadAnswer{}, err
	}
	answer := InheritedReadAnswer{Request: request, Covered: predecessors[:taken]}
	if taken < len(predecessors) {
		answer.Next = predecessors[taken].Session
	}
	return answer, nil
}

func AcceptFrameMailbox(f Frame, c FrameAcceptanceContext) bool {
	switch {
	case f.Mailbox == MailboxKindRole:
		return slices.Contains(c.RoleMailboxes, f.Subject)
	case f.Mailbox != MailboxKindSession || f.MailboxSession == "":
		return false
	case f.MailboxSession == c.Session:
		return true
	}
	p := c.Pending
	return f.Kind == FrameKindCatchup &&
		p != nil && p.Kind == CatchupRequestInheritedRead &&
		f.CatchupRequestID == p.Request &&
		slices.Contains(p.Covered, f.MailboxSession)
}

func (r *recordReader) integerWithin(key string, least, max uint64) uint64 {
	if r.failed() != nil {
		return 0
	}
	value, ok := WholeNumber(r.fields[key], max)
	if !ok || value < least {
		r.fail("%s is not a whole number from %d to %d", key, least, max)
	}
	return value
}

func DecodeRoleCatchupRequest(raw []byte) (RoleCatchupRequest, error) {
	r := readRecord("role catch-up request", raw, 0)
	r.keys([]string{"v", "request", "project", "role", "position", "max_frames", "max_bytes"})
	r.version(CatchupFormVersion)
	var request RoleCatchupRequest
	request.Request = r.matching("request", isRandomID, "32 lowercase hexadecimal characters")
	r.decode("project", &request.Project, "a string")
	r.decode("role", &request.Role, "a string")
	if r.failed() == nil {
		if _, err := RoleMailboxSubject(request.Project, request.Role); err != nil {
			r.fail("names no role mailbox: %v", err)
		}
	}
	request.Position = r.integer("position", JSONSequenceMax)
	request.MaxFrames = int(r.integerWithin("max_frames", 1, StoredReadPageMaxItems))
	request.MaxBytes = int64(r.integerWithin("max_bytes", RoleServiceFrameMaxBytes, JSONSequenceMax))
	if err := r.failed(); err != nil {
		return RoleCatchupRequest{}, err
	}
	return request, nil
}

func EncodeRoleCatchupRequest(r RoleCatchupRequest) ([]byte, error) {
	out := append(appendFormHead(r.Request), `,"project":`...)
	out = AppendJSONString(out, r.Project)
	out = append(out, `,"role":`...)
	out = AppendJSONString(out, r.Role)
	out = append(out, `,"position":`...)
	out, err := appendJSONSequence(out, r.Position)
	if err != nil {
		return nil, err
	}
	out = append(out, `,"max_frames":`...)
	out = strconv.AppendInt(out, int64(r.MaxFrames), 10)
	out = append(out, `,"max_bytes":`...)
	out = strconv.AppendInt(out, r.MaxBytes, 10)
	out = append(out, '}')
	if _, err := DecodeRoleCatchupRequest(out); err != nil {
		return nil, err
	}
	return out, nil
}

func (r *recordReader) roleGap(subject, streamID string, lastSeq uint64) FrameGap {
	kind := r.word("kind", roleGapKinds)
	if !r.has("from") && !r.has("through") {
		r.keys([]string{"kind", "covered_seq"})
		covered := r.integer("covered_seq", JSONSequenceMax)
		if r.failed() == nil && covered == 0 {
			r.fail("covered_seq is not a whole number from 1 to %d", uint64(JSONSequenceMax))
		}
		if r.failed() == nil && covered > lastSeq {
			r.fail("covered_seq %d is above last_seq %d", covered, lastSeq)
		}
		if r.failed() != nil {
			return FrameGap{}
		}
		digest, err := GapDigest(subject, streamID, covered)
		if err != nil {
			r.fail("%v", err)
		}
		return FrameGap{Kind: kind, Form: GapFormScalar, CoveredSeq: &covered, Digest: digest}
	}
	r.keys([]string{"kind", "from", "through"})
	from := r.integer("from", JSONSequenceMax)
	through := r.integer("through", JSONSequenceMax)
	switch {
	case r.failed() != nil:
		return FrameGap{}
	case kind != GapKindRetention:
		r.fail("a %s gap has no range form", kind)
		return FrameGap{}
	case from >= through:
		r.fail("the interval (%d, %d] is empty", from, through)
		return FrameGap{}
	case through > lastSeq:
		r.fail("through %d is above last_seq %d", through, lastSeq)
		return FrameGap{}
	}
	digest, err := GapRangeDigest(subject, streamID, from, through)
	if err != nil {
		r.fail("%v", err)
	}
	return FrameGap{Kind: kind, Form: GapFormRange, From: &from, Through: &through, Digest: digest}
}

func DecodeRoleCatchupAnswer(raw []byte, req RoleCatchupRequest) (RoleCatchupAnswer, error) {
	subject, err := RoleMailboxSubject(req.Project, req.Role)
	if err != nil {
		return RoleCatchupAnswer{}, fmt.Errorf("native: role catch-up answer: the request names no role mailbox: %w", err)
	}
	r := readRecord("role catch-up answer", raw, 0)
	if r.has("outcome") {
		answer := RoleCatchupAnswer{
			Outcome: r.matching("outcome", func(outcome string) bool { return outcome == "unavailable" }, "unavailable"),
		}
		r.keys([]string{"v", "request", "outcome", "retry_after_ms"})
		r.version(CatchupFormVersion)
		answer.Request = r.matching("request", func(id string) bool { return id == req.Request }, "the request's id "+req.Request)
		answer.RetryAfterMs = r.integerWithin("retry_after_ms", 1, JSONSequenceMax)
		if err := r.failed(); err != nil {
			return RoleCatchupAnswer{}, err
		}
		return answer, nil
	}
	r.keys([]string{"v", "request", "mailbox_stream_id", "last_seq", "frames", "gaps"})
	r.version(CatchupFormVersion)
	answer := RoleCatchupAnswer{
		Request:         r.matching("request", func(id string) bool { return id == req.Request }, "the request's id "+req.Request),
		MailboxStreamID: r.streamIdentity("mailbox_stream_id"),
		LastSeq:         r.integer("last_seq", JSONSequenceMax),
	}
	if r.failed() == nil && answer.LastSeq < req.Position {
		r.fail("last_seq %d is below the requested position %d", answer.LastSeq, req.Position)
	}
	frames := r.integer("frames", StoredReadPageMaxItems)
	if r.failed() == nil && frames > answer.LastSeq {
		r.fail("frames %d is above last_seq %d", frames, answer.LastSeq)
	}
	answer.Frames = int(frames)
	values := r.array("gaps")
	if r.failed() == nil {
		answer.Gaps = make([]FrameGap, 0, len(values))
		for i, value := range values {
			gap := r.object("gap "+strconv.Itoa(i), value).roleGap(subject, answer.MailboxStreamID, answer.LastSeq)
			if r.failed() != nil {
				break
			}
			answer.Gaps = append(answer.Gaps, gap)
		}
	}
	if err := r.failed(); err != nil {
		return RoleCatchupAnswer{}, err
	}
	return answer, nil
}

func EncodeRoleCatchupAnswer(a RoleCatchupAnswer, req RoleCatchupRequest) ([]byte, error) {
	if a.Outcome != "" {
		if a.Outcome != "unavailable" {
			return nil, fmt.Errorf("native: role catch-up answer: unknown outcome %q", a.Outcome)
		}
		if a.MailboxStreamID != "" || a.LastSeq != 0 || a.Frames != 0 || len(a.Gaps) != 0 {
			return nil, fmt.Errorf("native: role catch-up answer: success fields beside unavailable")
		}
		out := append(appendFormHead(a.Request), `,"outcome":"unavailable","retry_after_ms":`...)
		out = strconv.AppendUint(out, a.RetryAfterMs, 10)
		out = append(out, '}')
		if _, err := DecodeRoleCatchupAnswer(out, req); err != nil {
			return nil, err
		}
		return out, nil
	}
	if a.RetryAfterMs != 0 {
		return nil, fmt.Errorf("native: role catch-up answer: retry_after_ms beside success")
	}
	out := append(appendFormHead(a.Request), `,"mailbox_stream_id":`...)
	out = AppendJSONString(out, a.MailboxStreamID)
	out = append(out, `,"last_seq":`...)
	out, err := appendJSONSequence(out, a.LastSeq)
	if err != nil {
		return nil, err
	}
	out = append(out, `,"frames":`...)
	out = strconv.AppendInt(out, int64(a.Frames), 10)
	out = append(out, `,"gaps":[`...)
	for i, gap := range a.Gaps {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, `{"kind":`...)
		out = AppendJSONString(out, gap.Kind)
		switch {
		case gap.Form == GapFormScalar && gap.CoveredSeq != nil:
			out = append(out, `,"covered_seq":`...)
			out, err = appendJSONSequence(out, *gap.CoveredSeq)
		case gap.Form == GapFormRange && gap.From != nil && gap.Through != nil:
			out = append(out, `,"from":`...)
			if out, err = appendJSONSequence(out, *gap.From); err == nil {
				out = append(out, `,"through":`...)
				out, err = appendJSONSequence(out, *gap.Through)
			}
		default:
			err = fmt.Errorf("native: role catch-up answer: gap %d is neither a scalar gap nor a range", i)
		}
		if err != nil {
			return nil, err
		}
		out = append(out, '}')
	}
	out = append(out, "]}"...)
	if _, err := DecodeRoleCatchupAnswer(out, req); err != nil {
		return nil, err
	}
	return out, nil
}
