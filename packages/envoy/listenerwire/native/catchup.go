package native

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// The wire forms of two catch-up reads, the pieces of catch-up's tail check that this package
// declares, and the frame-acceptance check of a frame's mailbox: the twins of packages/contracts'
// src/envoy-native-catchup.ts, and fixtures/envoy-native/inherited-read.json and
// fixtures/envoy-native/role-catchup.json hold both languages to the same bytes.
//
// The inherited read is how a successor N reads the direct mail of the predecessors its session's
// succession links name. Each heartbeat tail check and each inherited-read request carries a
// progress report in its ProgressReportField: for each predecessor, its session id and the last
// sequence of its copies the library handled since its last report, for at most the predecessors
// of the answer before it (ProgressReportWithin). The tail check's answer says in its
// PredecessorMailField whether any predecessor holds a copy that can reach N, and the library then
// sends an inherited read. That read sends the predecessors' copies in catch-up frames of its
// request, each naming the predecessor's context mailbox in Nats-Subject (Frame.MailboxSession and
// MailboxContext), and its answer lists the predecessors it covered, each with the last sequence it
// sent, and names the predecessor to go on from where the next entry would pass the stored-read
// page budget (InheritedReadPageTake), so a chain of any length is listed in pages. The tail check's
// request and answer are the catch-up service's own types, which carry the first two pieces;
// nothing here declares them.
//
// The ordered role catch-up is the read with which a role holder fills the gap before a role copy
// whose predecessor is above its position: a request on RoleCatchupSubject,
// envoy.roles.v1.catchup.session.<sid>.<ctx>, the role service's request subject, which bounds its
// page by a count of frames and of bytes; catch-up frames of that request in one chain, which
// BuildServiceFrame makes; and an answer that names its last frame's sequence, the last of the
// page, and carries gap evidence at or below it, each gap as a gap with its gap digest.
//
// The requests and answers are JSON in the rules of the context records: one object with no white
// space and its fields in the order each encoder writes them, v (CatchupFormVersion) first; a
// request id as 32 lowercase hexadecimal characters, 128 random bits; and each sequence a whole
// number in decimal from 0 to JSONSequenceMax. Each decoder refuses text CheckJSONText refuses, a v
// other than CatchupFormVersion, a missing or unknown field and a value of another form, and each
// encoder refuses what its decoder refuses.

// PredecessorSeq is a predecessor and a last sequence of its copies, the entry of a progress report
// and of an inherited read's answer. In a progress report LastSeq is the last sequence of the
// predecessor's copies that the library handled since its last report, at least 1; in an answer,
// the last sequence the read sent N from that predecessor, 0 where it sent none.
type PredecessorSeq struct {
	Session string
	LastSeq uint64
}

// ProgressReport is the progress field of a tail check or inherited-read request.
type ProgressReport []PredecessorSeq

// PredecessorMail is the tail check's predecessor_mail answer, true when inherited mail is
// available, or a retention gap item an inherited read sends in the place of a copy not for N.
type PredecessorMail bool

// InheritedReadRequest is an inherited-read request: its id, which each catch-up frame of the read
// names in Envoy-Frame-Request, its progress report, and From, the predecessor the read goes on
// from, which the answer before it named in Next, empty for a read from the start of N's chain.
type InheritedReadRequest struct {
	Request  string
	Progress ProgressReport
	From     string
}

// InheritedReadAnswer is an inherited read's answer: the predecessors the read covered, in the
// chain's order, each with the last sequence it sent, and Next, the predecessor to go on from, the
// first the read left out, empty where Covered reaches the end of N's chain.
type InheritedReadAnswer struct {
	Request string
	Covered []PredecessorSeq
	Next    string
}

// PendingCatchupRequest is a context's pending catch-up request: its kind (CatchupRequestMergedView,
// CatchupRequestInheritedRead or CatchupRequestRole), its id, and for an inherited read, Covered,
// the session ids of the predecessors the read covered.
type PendingCatchupRequest struct {
	Kind    string
	Request string
	Covered []string
}

// FrameAcceptanceContext is the context a frame's mailbox is accepted for: its own session, every
// context mailbox of which it reads, the mailbox subjects of the roles it holds, and its pending
// catch-up request, nil for none.
type FrameAcceptanceContext struct {
	Session       string
	RoleMailboxes []string
	Pending       *PendingCatchupRequest
}

// RoleCatchupRequest is an ordered role catch-up request: its id, the role's project (a project
// key, or the project-less token for a role of no project) and the role, each in a field of its
// own, which name the role mailbox the read returns, the requested position, above which the read
// returns that mailbox's copies, and the page's bounds, both required: MaxFrames, the most frames,
// from 1 to StoredReadPageMaxItems, the operation-scoped stored read's page, and MaxBytes, the most
// bytes, from RoleServiceFrameMaxBytes, which admits one frame, to JSONSequenceMax.
type RoleCatchupRequest struct {
	Request   string
	Project   string
	Role      string
	Position  uint64
	MaxFrames int
	MaxBytes  int64
}

// RoleCatchupAnswer is an ordered role catch-up's answer: the identity of the mailbox stream the
// service read, which each gap digest hashes; LastSeq, the sequence of the read's last frame, the
// last of the page the request's bounds allow, or the requested position where it sent none; and
// the read's gap evidence, at or below LastSeq, at or below the requested position included. Each
// gap is one of roleGapKinds with its gap digest and no field a reader could take for a handled
// message: a scalar gap names its covered sequence, and a retention descriptor's gap its interval
// (From, Through] and its range digest. An encoder writes no digest; the decoder computes each.
type RoleCatchupAnswer struct {
	Request         string
	MailboxStreamID string
	LastSeq         uint64
	Gaps            []FrameGap
}

// readPredecessorSeqs reads raw as a list of entries {session, last_seq}, each last_seq at least
// least, no predecessor named twice, into r's first refusal.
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

// appendOptionalSession appends session as a JSON string, or null where it is empty.
func appendOptionalSession(out []byte, session string) []byte {
	if session == "" {
		return append(out, "null"...)
	}
	return AppendJSONString(out, session)
}

// optionalSession reads a field that is null, read as empty, or a session id of the native path.
func (r *recordReader) optionalSession(key string) string {
	if r.failed() != nil || IsJSONNull(r.fields[key]) {
		return ""
	}
	return r.session(key)
}

// DecodeProgressReport reads a progress report, the JSON list a tail check's or an inherited-read
// request's ProgressReportField holds: each entry a predecessor's session id and a last_seq of at
// least 1, no predecessor named twice, and an empty list for a report of none.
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

// EncodeProgressReport writes report, refusing what DecodeProgressReport refuses.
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

// ProgressReportWithin reports whether a progress report keeps to the answer before it: every
// predecessor it names is one that answer covered, at or below the last sequence the answer sent
// from it, since the library handles only copies a read sent it. With no inherited-read answer
// before it (nil), as after a tail check's, a report names none.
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

// DecodePredecessorMail reads the tail check's predecessor answer, the JSON boolean its
// PredecessorMailField holds: true where a predecessor holds a copy that can reach N, so the library
// sends an inherited read.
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

// EncodePredecessorMail writes the tail check's predecessor answer, true or false.
func EncodePredecessorMail(held PredecessorMail) []byte {
	return strconv.AppendBool(nil, bool(held))
}

// appendFormHead appends a request's or an answer's opening: v and its request id.
func appendFormHead(request string) []byte {
	out := append([]byte(`{"v":`), strconv.Itoa(CatchupFormVersion)...)
	out = append(out, `,"request":`...)
	return AppendJSONString(out, request)
}

// DecodeInheritedReadRequest reads an inherited-read request: its request id, its progress report
// (DecodeProgressReport) and the predecessor it goes on from, null, read as empty, for a read from
// the start of N's chain.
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

// EncodeInheritedReadRequest writes r, fields in this order: v, request, progress and from,
// refusing what DecodeInheritedReadRequest refuses.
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

// DecodeInheritedReadAnswer reads an inherited read's answer. It refuses a predecessor covered
// twice, a next that the answer also covers, and a next beside no covered predecessor, since every
// page covers at least one.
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

// EncodeInheritedReadAnswer writes a, fields in this order: v, request, covered and next, refusing
// what DecodeInheritedReadAnswer refuses.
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

// inheritedReadPageRequest stands for the request id of the answer InheritedReadPageTake measures:
// every request id is randomIDHexLength lowercase hexadecimal characters, which JSON writes as they
// are, so any one gives an answer its size. The TypeScript twin measures with the same id.
var inheritedReadPageRequest = strings.Repeat("0", randomIDHexLength)

// InheritedReadPageTake is the number of predecessor entries one answer takes, in chain order: the
// most whose answer, as EncodeInheritedReadAnswer writes it with the first predecessor left out as
// its next, fits StoredReadPageBudgetBytes(sourceLimit). The first entry that would pass that
// budget belongs to the next page. An answer grows with each entry it covers, so a search by
// doubling and then halving finds the count, encoding O(k log k) entries for a page of k.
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

// BuildInheritedReadAnswer builds one answer within R5's stored-read page budget. Next names the
// first predecessor left out, never a covered one. Covered is a slice of predecessors.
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

// AcceptFrameMailbox is the frame-acceptance check of the mailbox a decoded frame names in
// Nats-Subject, as "Accounts and what a client accepts" rules for a context: a context mailbox of
// its own session, its own or another context's, which a replacement context reads; a role mailbox
// of a role it holds; and a context mailbox of another session only in a catch-up frame of the
// context's pending inherited-read request, whose Envoy-Frame-Request names that request and which
// covered that mailbox's session. A catch-up frame naming a mailbox its request did not cover fails,
// and so does every other frame naming a mailbox of another session: a republished frame, a role
// frame, and a catch-up frame of any other request. The request chain a catch-up frame keeps is the
// library's to check.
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

// integerWithin reads a whole number from least to max.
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

// DecodeRoleCatchupRequest reads an ordered role catch-up request. It refuses a project that is
// neither a project key nor the project-less token, a role that is not one subject token, as
// RoleMailboxSubject does, and a request that lacks either page bound or holds one outside its
// range.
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

// EncodeRoleCatchupRequest writes r, fields in this order: v, request, project, role, position,
// max_frames and max_bytes, refusing what DecodeRoleCatchupRequest refuses. It goes on
// RoleCatchupSubject of the context that sends it.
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

// roleGap reads one gap of a role catch-up answer: a scalar gap {kind, covered_seq} of a covered
// sequence from 1 to lastSeq, or a retention descriptor's gap {kind, from, through}, its kind
// retention and 0 <= from < through <= lastSeq, each with its digest over the role mailbox subject
// and the stream identity.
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

// DecodeRoleCatchupAnswer reads an ordered role catch-up's answer to req, the pending request it
// answers. It refuses an answer naming another request id, a last_seq below the requested
// position, a gap above last_seq and a gap that is not one of roleGap's forms. Each gap decodes as
// a gap of its kind: a gap at or below the requested position is gap evidence like any other, and
// a retention descriptor's gap is the range form with the range digest GapRangeDigest computes,
// never a scalar gap.
func DecodeRoleCatchupAnswer(raw []byte, req RoleCatchupRequest) (RoleCatchupAnswer, error) {
	subject, err := RoleMailboxSubject(req.Project, req.Role)
	if err != nil {
		return RoleCatchupAnswer{}, fmt.Errorf("native: role catch-up answer: the request names no role mailbox: %w", err)
	}
	r := readRecord("role catch-up answer", raw, 0)
	r.keys([]string{"v", "request", "mailbox_stream_id", "last_seq", "gaps"})
	r.version(CatchupFormVersion)
	answer := RoleCatchupAnswer{
		Request:         r.matching("request", func(id string) bool { return id == req.Request }, "the request's id "+req.Request),
		MailboxStreamID: r.streamIdentity("mailbox_stream_id"),
		LastSeq:         r.integer("last_seq", JSONSequenceMax),
	}
	if r.failed() == nil && answer.LastSeq < req.Position {
		r.fail("last_seq %d is below the requested position %d", answer.LastSeq, req.Position)
	}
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

// EncodeRoleCatchupAnswer writes a, the answer to req, fields in this order: v, request,
// mailbox_stream_id, last_seq and gaps, each gap {kind, covered_seq} or {kind, from, through} by its
// Form and with no digest, refusing what DecodeRoleCatchupAnswer refuses.
func EncodeRoleCatchupAnswer(a RoleCatchupAnswer, req RoleCatchupRequest) ([]byte, error) {
	out := append(appendFormHead(a.Request), `,"mailbox_stream_id":`...)
	out = AppendJSONString(out, a.MailboxStreamID)
	out = append(out, `,"last_seq":`...)
	out, err := appendJSONSequence(out, a.LastSeq)
	if err != nil {
		return nil, err
	}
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
