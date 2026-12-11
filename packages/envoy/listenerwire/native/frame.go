package native

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// A frame is either one NATS republished from ENVOY_MAILBOXES, which carries no Envoy-Frame, or a
// service frame the catch-up or role service published itself with Envoy-Frame and the headers
// NATS sets on a republish. DecodeFrame tells them apart and refuses a frame that lacks a header
// its kind needs or carries one its kind does not allow; a client drops and counts a refused
// frame. A gap reaches the reader as a gap, with no field a reader could take for a handled
// message. The TypeScript twin is packages/contracts/src/envoy-native-frames.ts, and both run
// fixtures/envoy-native/frames.json.

// FrameError is the refusal of a frame, or of the stored copy a service frame is built from: its
// Reason (RefusalMissingHeader, RefusalForbiddenHeader, RefusalDuplicateHeader or
// RefusalInvalidHeader) and the header it names.
type FrameError struct {
	Reason string
	Header string
}

func (e *FrameError) Error() string {
	return fmt.Sprintf("native: frame refused: %s %s", e.Reason, e.Header)
}

// Frame is a frame DecodeFrame took.
type Frame struct {
	// Kind is FrameKindRepublished, FrameKindCatchup or FrameKindRole.
	Kind string `json:"kind"`
	// Mailbox is MailboxKindSession or MailboxKindRole.
	Mailbox string `json:"mailbox"`
	// Subject is Nats-Subject: the stored copy's mailbox subject.
	Subject  string `json:"subject"`
	Sequence uint64 `json:"sequence,string"`
	// StoredAtNs is Nats-Time-Stamp in nanoseconds since the Unix epoch.
	StoredAtNs int64 `json:"stored_at_ns,string"`
	// LastSequence is Nats-Last-Sequence: NATS's subject predecessor on a republished frame, the
	// request chain's previous frame on a catch-up frame, the copy's stored predecessor on a role
	// frame.
	LastSequence     uint64 `json:"last_sequence,string"`
	MailboxStreamID  string `json:"mailbox_stream_id"`
	CatchupRequestID string `json:"catchup_request_id,omitempty"`
	// RoleRequest is a role frame's lease holder and epoch pair.
	RoleRequest *RoleFrameRequest `json:"role_request,omitempty"`
	// RolePredecessor is a role mailbox item's stored Envoy-Role-Predecessor.
	RolePredecessor *uint64   `json:"role_predecessor,omitempty,string"`
	Item            FrameItem `json:"item"`
}

// StoredAt is the frame's Nats-Time-Stamp.
func (f Frame) StoredAt() time.Time {
	return time.Unix(0, f.StoredAtNs).UTC()
}

// RoleFrameRequest is the role lease's holder and epoch pair a role frame names in
// Envoy-Frame-Request as "<holder>.<holder_generation>.<holder_epoch>".
type RoleFrameRequest struct {
	Holder           string `json:"holder"`
	HolderGeneration uint64 `json:"holder_generation,string"`
	HolderEpoch      uint64 `json:"holder_epoch,string"`
}

// FrameItem is what a frame carries: a data copy (ItemTypeCopy), a registration or rebuild marker
// (ItemTypeMarker) or a gap (ItemTypeGap).
type FrameItem struct {
	Type   string     `json:"type"`
	Copy   *FrameCopy `json:"copy,omitempty"`
	Marker string     `json:"marker,omitempty"`
	Gap    *FrameGap  `json:"gap,omitempty"`
}

// FrameCopy is a data copy as a frame carries it. A session copy names its source; a role copy
// has none.
type FrameCopy struct {
	PublicationDigest string  `json:"publication_digest"`
	OriginSubject     string  `json:"origin_subject"`
	OriginProject     string  `json:"origin_project"`
	SourceStreamID    string  `json:"source_stream_id,omitempty"`
	SourceSeq         *uint64 `json:"source_seq,omitempty,string"`
}

// FrameGap is a gap as a frame carries it, which names no publication digest, so no reader can
// take it for a handled message. A session mailbox's gap names only its kind. A role gap names
// its form and its gap digest: a scalar gap its covered sequence (a lost gap's is its own marker's
// sequence), a range gap the descriptor's interval (From, Through].
type FrameGap struct {
	Kind       string  `json:"kind"`
	Form       string  `json:"form,omitempty"`
	CoveredSeq *uint64 `json:"covered_seq,omitempty,string"`
	From       *uint64 `json:"from,omitempty,string"`
	Through    *uint64 `json:"through,omitempty,string"`
	Digest     string  `json:"digest,omitempty"`
}

var (
	// republishKept are the headers of a copy's publish that NATS reads: a republished frame
	// carries them from the stored copy, and a service frame sets none of them.
	republishKept = []string{
		HeaderNatsTTL,
		HeaderNatsMsgID,
		HeaderNatsExpectedLastSubjectSequence,
		HeaderNatsExpectedLastSubjectSequenceSubject,
	}
	frameHeaders = append([]string{
		HeaderNatsStream,
		HeaderNatsSubject,
		HeaderNatsSequence,
		HeaderNatsTimeStamp,
		HeaderNatsLastSequence,
	}, republishKept...)
	gapHeaders = []string{HeaderGapKind, HeaderGapSeq, HeaderGapFrom, HeaderGapThrough}
	// itemHeaders are the stored copy's Envoy- headers a service frame carries over, in the order
	// it writes them.
	itemHeaders = append([]string{
		HeaderPublicationDigest,
		HeaderOriginSubject,
		HeaderOriginProject,
		HeaderSourceStreamID,
		HeaderSourceSeq,
		HeaderRolePredecessor,
		HeaderMarker,
	}, gapHeaders...)
	copyOnlyHeaders = []string{HeaderOriginSubject, HeaderOriginProject, HeaderSourceStreamID, HeaderSourceSeq}
)

// frameReader reads one header block, ending at the first refusal.
type frameReader struct {
	headers map[string]string
}

// newFrameReader takes headers by name, refusing a name that holds two values: the smallest such
// name, so both languages name the same one.
func newFrameReader(headers map[string][]string) (*frameReader, error) {
	r := &frameReader{headers: make(map[string]string, len(headers))}
	duplicate := ""
	for name, values := range headers {
		if len(values) == 0 {
			continue
		}
		if len(values) > 1 && (duplicate == "" || name < duplicate) {
			duplicate = name
		}
		r.headers[name] = values[len(values)-1]
	}
	if duplicate != "" {
		return nil, refusal(RefusalDuplicateHeader, duplicate)
	}
	return r, nil
}

func refusal(reason, header string) error {
	return &FrameError{Reason: reason, Header: header}
}

func (r *frameReader) has(name string) bool {
	_, ok := r.headers[name]
	return ok
}

func (r *frameReader) required(name string) (string, error) {
	value, ok := r.headers[name]
	if !ok {
		return "", refusal(RefusalMissingHeader, name)
	}
	return value, nil
}

func (r *frameReader) forbid(names ...string) error {
	for _, name := range names {
		if r.has(name) {
			return refusal(RefusalForbiddenHeader, name)
		}
	}
	return nil
}

func (r *frameReader) requiredValue(name string, valid func(string) bool) (string, error) {
	value, err := r.required(name)
	if err != nil {
		return "", err
	}
	if !valid(value) {
		return "", refusal(RefusalInvalidHeader, name)
	}
	return value, nil
}

func (r *frameReader) requiredSequence(name string) (uint64, error) {
	value, err := r.required(name)
	if err != nil {
		return 0, err
	}
	seq, ok := ParseSequence(value)
	if !ok {
		return 0, refusal(RefusalInvalidHeader, name)
	}
	return seq, nil
}

func parseRoleRequest(value string) (*RoleFrameRequest, bool) {
	parts := strings.Split(value, ".")
	if len(parts) != 3 || !validSubjectToken(parts[0]) || len(parts[0]) > SubjectMaxBytes {
		return nil, false
	}
	generation, ok := ParseSequence(parts[1])
	if !ok {
		return nil, false
	}
	epoch, ok := ParseSequence(parts[2])
	if !ok {
		return nil, false
	}
	return &RoleFrameRequest{Holder: parts[0], HolderGeneration: generation, HolderEpoch: epoch}, true
}

// item reads the item a stored copy's Envoy- headers describe, and a role mailbox item's
// predecessor.
func (r *frameReader) item(mailbox, subject string, sequence uint64, streamID string) (FrameItem, *uint64, error) {
	var rolePredecessor *uint64
	if mailbox == MailboxKindRole {
		predecessor, err := r.requiredSequence(HeaderRolePredecessor)
		if err != nil {
			return FrameItem{}, nil, err
		}
		if predecessor >= sequence {
			return FrameItem{}, nil, refusal(RefusalInvalidHeader, HeaderRolePredecessor)
		}
		rolePredecessor = &predecessor
	} else if err := r.forbid(HeaderRolePredecessor); err != nil {
		return FrameItem{}, nil, err
	}
	item, err := r.itemBody(mailbox, subject, sequence, streamID)
	return item, rolePredecessor, err
}

func (r *frameReader) itemBody(mailbox, subject string, sequence uint64, streamID string) (FrameItem, error) {
	marker, isMarker := r.headers[HeaderMarker]
	if !isMarker {
		return r.copyItem(mailbox)
	}
	// A role mailbox holds role copies and the role service's gap markers; registration and
	// rebuild markers are fan-out's, in session mailboxes.
	if !slices.Contains(markerKinds, marker) || (mailbox == MailboxKindRole && marker != MarkerGap) {
		return FrameItem{}, refusal(RefusalInvalidHeader, HeaderMarker)
	}
	if err := r.forbid(copyOnlyHeaders...); err != nil {
		return FrameItem{}, err
	}
	// A role gap marker may keep the digest its id is made from; no other marker names one.
	if mailbox == MailboxKindRole {
		if digest, ok := r.headers[HeaderPublicationDigest]; ok && !isDigestHex(digest) {
			return FrameItem{}, refusal(RefusalInvalidHeader, HeaderPublicationDigest)
		}
	} else if err := r.forbid(HeaderPublicationDigest); err != nil {
		return FrameItem{}, err
	}
	if marker != MarkerGap {
		if err := r.forbid(gapHeaders...); err != nil {
			return FrameItem{}, err
		}
		return FrameItem{Type: ItemTypeMarker, Marker: marker}, nil
	}
	gap, err := r.gap(mailbox, subject, sequence, streamID)
	if err != nil {
		return FrameItem{}, err
	}
	return FrameItem{Type: ItemTypeGap, Gap: gap}, nil
}

func (r *frameReader) copyItem(mailbox string) (FrameItem, error) {
	if err := r.forbid(gapHeaders...); err != nil {
		return FrameItem{}, err
	}
	var copy FrameCopy
	var err error
	if copy.PublicationDigest, err = r.requiredValue(HeaderPublicationDigest, isDigestHex); err != nil {
		return FrameItem{}, err
	}
	if copy.OriginSubject, err = r.requiredValue(HeaderOriginSubject, validOriginSubject); err != nil {
		return FrameItem{}, err
	}
	if copy.OriginProject, err = r.requiredValue(HeaderOriginProject, validOriginProject); err != nil {
		return FrameItem{}, err
	}
	if mailbox == MailboxKindRole {
		if err := r.forbid(HeaderSourceStreamID, HeaderSourceSeq); err != nil {
			return FrameItem{}, err
		}
		return FrameItem{Type: ItemTypeCopy, Copy: &copy}, nil
	}
	if copy.SourceStreamID, err = r.requiredValue(HeaderSourceStreamID, ValidStreamID); err != nil {
		return FrameItem{}, err
	}
	sourceSeq, err := r.requiredSequence(HeaderSourceSeq)
	if err != nil {
		return FrameItem{}, err
	}
	if sourceSeq < 1 {
		return FrameItem{}, refusal(RefusalInvalidHeader, HeaderSourceSeq)
	}
	copy.SourceSeq = &sourceSeq
	return FrameItem{Type: ItemTypeCopy, Copy: &copy}, nil
}

func (r *frameReader) gap(mailbox, subject string, sequence uint64, streamID string) (*FrameGap, error) {
	kinds := roleGapKinds
	if mailbox == MailboxKindSession {
		kinds = sessionGapKinds
	}
	kind, err := r.requiredValue(HeaderGapKind, func(value string) bool { return slices.Contains(kinds, value) })
	if err != nil {
		return nil, err
	}
	if mailbox == MailboxKindSession {
		if err := r.forbid(HeaderGapSeq, HeaderGapFrom, HeaderGapThrough); err != nil {
			return nil, err
		}
		return &FrameGap{Kind: kind}, nil
	}
	if kind == GapKindLost {
		// A lost marker stands for a message outside the current history: its own sequence is the
		// only current coordinate, never the old one.
		if err := r.forbid(HeaderGapSeq, HeaderGapFrom, HeaderGapThrough); err != nil {
			return nil, err
		}
		return scalarGap(kind, subject, streamID, sequence)
	}
	if kind == GapKindRetention && (r.has(HeaderGapFrom) || r.has(HeaderGapThrough)) {
		if err := r.forbid(HeaderGapSeq); err != nil {
			return nil, err
		}
		from, err := r.requiredSequence(HeaderGapFrom)
		if err != nil {
			return nil, err
		}
		through, err := r.requiredSequence(HeaderGapThrough)
		if err != nil {
			return nil, err
		}
		if from >= through {
			return nil, refusal(RefusalInvalidHeader, HeaderGapThrough)
		}
		digest, err := GapRangeDigest(subject, streamID, from, through)
		if err != nil {
			return nil, err
		}
		return &FrameGap{Kind: kind, Form: GapFormRange, From: &from, Through: &through, Digest: digest}, nil
	}
	if err := r.forbid(HeaderGapFrom, HeaderGapThrough); err != nil {
		return nil, err
	}
	covered, err := r.requiredSequence(HeaderGapSeq)
	if err != nil {
		return nil, err
	}
	if covered < 1 || covered > sequence {
		return nil, refusal(RefusalInvalidHeader, HeaderGapSeq)
	}
	return scalarGap(kind, subject, streamID, covered)
}

func scalarGap(kind, subject, streamID string, covered uint64) (*FrameGap, error) {
	digest, err := GapDigest(subject, streamID, covered)
	if err != nil {
		return nil, err
	}
	return &FrameGap{Kind: kind, Form: GapFormScalar, CoveredSeq: &covered, Digest: digest}, nil
}

func (r *frameReader) frame() (Frame, error) {
	var f Frame
	if _, err := r.requiredValue(HeaderNatsStream, func(value string) bool { return value == MailboxStream }); err != nil {
		return f, err
	}
	switch kind, ok := r.headers[HeaderFrame]; {
	case !ok:
		f.Kind = FrameKindRepublished
		if err := r.forbid(HeaderFrameRequest); err != nil {
			return f, err
		}
	case kind == FrameKindCatchup || kind == FrameKindRole:
		f.Kind = kind
		// A service frame sets no header a copy's publish carries for NATS: its age, its
		// duplicate id and its expectations belong to the stored copy.
		if err := r.forbid(republishKept...); err != nil {
			return f, err
		}
	default:
		return f, refusal(RefusalInvalidHeader, HeaderFrame)
	}
	unknown := ""
	for name := range r.headers {
		if strings.HasPrefix(name, "Envoy-") || slices.Contains(frameHeaders, name) {
			continue
		}
		if unknown == "" || name < unknown {
			unknown = name
		}
	}
	if unknown != "" {
		return f, refusal(RefusalForbiddenHeader, unknown)
	}

	var err error
	if f.Subject, err = r.required(HeaderNatsSubject); err != nil {
		return f, err
	}
	f.Mailbox = mailboxKindOf(f.Subject)
	// Only session mailboxes are republished, and a role frame is a role mailbox's.
	if f.Mailbox == "" ||
		(f.Kind == FrameKindRepublished && f.Mailbox != MailboxKindSession) ||
		(f.Kind == FrameKindRole && f.Mailbox != MailboxKindRole) {
		return f, refusal(RefusalInvalidHeader, HeaderNatsSubject)
	}
	if f.Sequence, err = r.requiredSequence(HeaderNatsSequence); err != nil {
		return f, err
	}
	if f.Sequence < 1 {
		return f, refusal(RefusalInvalidHeader, HeaderNatsSequence)
	}
	stamp, err := r.required(HeaderNatsTimeStamp)
	if err != nil {
		return f, err
	}
	storedAt, ok := ParseNatsTimeStamp(stamp)
	if !ok {
		return f, refusal(RefusalInvalidHeader, HeaderNatsTimeStamp)
	}
	f.StoredAtNs = storedAt.UnixNano()
	if f.LastSequence, err = r.requiredSequence(HeaderNatsLastSequence); err != nil {
		return f, err
	}
	if f.LastSequence >= f.Sequence {
		return f, refusal(RefusalInvalidHeader, HeaderNatsLastSequence)
	}
	if f.MailboxStreamID, err = r.requiredValue(HeaderMailboxStreamID, ValidStreamID); err != nil {
		return f, err
	}
	switch f.Kind {
	case FrameKindCatchup:
		if f.CatchupRequestID, err = r.requiredValue(HeaderFrameRequest, isRequestID); err != nil {
			return f, err
		}
	case FrameKindRole:
		value, err := r.required(HeaderFrameRequest)
		if err != nil {
			return f, err
		}
		if f.RoleRequest, ok = parseRoleRequest(value); !ok {
			return f, refusal(RefusalInvalidHeader, HeaderFrameRequest)
		}
	}
	if f.Item, f.RolePredecessor, err = r.item(f.Mailbox, f.Subject, f.Sequence, f.MailboxStreamID); err != nil {
		return f, err
	}
	// A live role frame's predecessor is its copy's stored one, which witnesses stored order.
	if f.Kind == FrameKindRole && f.LastSequence != *f.RolePredecessor {
		return f, refusal(RefusalInvalidHeader, HeaderNatsLastSequence)
	}
	return f, nil
}

// DecodeFrame is the frame headers (a nats.Header) describe, or a *FrameError refusing it. A
// frame with no Envoy-Frame is republished: it may carry the stored copy's Nats-TTL, Nats-Msg-Id
// and expectations, and no Envoy-Frame-Request. A service frame carries Envoy-Frame (catchup or
// role) and its request, and none of those four. Every frame carries Nats-Stream ENVOY_MAILBOXES,
// a mailbox Nats-Subject, Nats-Sequence, Nats-Time-Stamp, Nats-Last-Sequence and
// Envoy-Mailbox-Stream-Id; a role mailbox's item its Envoy-Role-Predecessor, which a live role
// frame's Nats-Last-Sequence equals. A header of neither family is refused; an Envoy- header the
// contract does not name is passed over, so a writer can add one without breaking a deployed
// reader.
func DecodeFrame(headers map[string][]string) (Frame, error) {
	r, err := newFrameReader(headers)
	if err != nil {
		return Frame{}, err
	}
	return r.frame()
}

// StoredCopy is a stored copy as a service read it.
type StoredCopy struct {
	Subject  string
	Sequence uint64
	StoredAt time.Time
	Headers  map[string][]string
}

// ServiceFrame is what a service frame is built from.
type ServiceFrame struct {
	// Kind is FrameKindCatchup or FrameKindRole.
	Kind   string
	Stored StoredCopy
	// ReadStreamID is the identity of the stream the service read the copy from, from
	// ENVOY_MAILBOXES' metadata at the read, never the stored copy's header.
	ReadStreamID string
	// RequestID is a catch-up frame's request id: 128 random bits as 32 lowercase hex
	// characters.
	RequestID string
	// LastSequence is a catch-up frame's chain predecessor: the mailbox sequence of the request's
	// previous frame, or its start cursor for its first frame.
	LastSequence uint64
	// Holder, HolderGeneration and HolderEpoch are a role frame's lease holder and epoch pair.
	Holder           string
	HolderGeneration uint64
	HolderEpoch      uint64
}

// BuildServiceFrame is the header block of a service frame of in.Stored, in this order:
// Nats-Stream ENVOY_MAILBOXES, Nats-Subject, Nats-Sequence, Nats-Time-Stamp, Nats-Last-Sequence,
// Envoy-Mailbox-Stream-Id (the read stream's), Envoy-Frame, Envoy-Frame-Request, then the stored
// copy's own Envoy- headers this contract names, unchanged, in itemHeaders' order. A catch-up
// frame's Nats-Last-Sequence is the request chain's previous frame; a role frame's is the copy's
// stored Envoy-Role-Predecessor, so a role frame of a copy without one is refused. The stored
// copy's Nats- headers and its own Envoy-Mailbox-Stream-Id are not carried, nor an Envoy- header
// the contract does not name, so the block keeps ServiceFrameHeaderMaxBytes. A stored copy the
// frame's decoder would refuse is refused here with the same *FrameError.
func BuildServiceFrame(in ServiceFrame) (Headers, error) {
	stored, err := newFrameReader(in.Stored.Headers)
	if err != nil {
		return nil, err
	}
	var lastSequence uint64
	var request string
	switch in.Kind {
	case FrameKindCatchup:
		if in.Holder != "" {
			return nil, errors.New("native: a catch-up frame names no role holder")
		}
		lastSequence, request = in.LastSequence, in.RequestID
	case FrameKindRole:
		if in.RequestID != "" || in.LastSequence != 0 {
			return nil, errors.New("native: a role frame's last sequence is its copy's stored predecessor, and it names no catch-up request")
		}
		if lastSequence, err = stored.requiredSequence(HeaderRolePredecessor); err != nil {
			return nil, err
		}
		request = in.Holder + "." + FormatSequence(in.HolderGeneration) + "." + FormatSequence(in.HolderEpoch)
	default:
		return nil, fmt.Errorf("native: %q is no service frame kind", in.Kind)
	}
	stamp, err := FormatNatsTimeStamp(in.Stored.StoredAt)
	if err != nil {
		return nil, err
	}
	headers := make(Headers, 0, 8+len(itemHeaders))
	headers = append(headers,
		HeaderField{HeaderNatsStream, MailboxStream},
		HeaderField{HeaderNatsSubject, in.Stored.Subject},
		HeaderField{HeaderNatsSequence, FormatSequence(in.Stored.Sequence)},
		HeaderField{HeaderNatsTimeStamp, stamp},
		HeaderField{HeaderNatsLastSequence, FormatSequence(lastSequence)},
		HeaderField{HeaderMailboxStreamID, in.ReadStreamID},
		HeaderField{HeaderFrame, in.Kind},
		HeaderField{HeaderFrameRequest, request},
	)
	for _, name := range itemHeaders {
		if value, ok := stored.headers[name]; ok {
			headers = append(headers, HeaderField{name, value})
		}
	}
	if _, err := DecodeFrame(headers.Map()); err != nil {
		return nil, err
	}
	return headers, nil
}

// CatchupGap is a catch-up answer's gap: its kind (catchupGapKinds) and the first sequence it
// covers.
type CatchupGap struct {
	Kind     string `json:"kind"`
	FirstSeq uint64 `json:"first_seq"`
}

// DecodeCatchupGap reads a catch-up answer's gap from its JSON: nil for null, else {kind,
// first_seq} with a kind of catchupGapKinds and a first sequence from 1 to JSONSequenceMax.
func DecodeCatchupGap(raw []byte) (*CatchupGap, error) {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, fmt.Errorf("native: a catch-up gap is not JSON: %w", err)
	}
	if value == nil {
		return nil, nil
	}
	fields, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("native: a catch-up gap is null or an object")
	}
	kind, ok := fields["kind"].(string)
	if !ok || !slices.Contains(catchupGapKinds, kind) {
		return nil, fmt.Errorf("native: a catch-up gap's kind %v is none of %v", fields["kind"], catchupGapKinds)
	}
	firstSeq, ok := jsonWholeNumber(fields["first_seq"])
	if !ok || firstSeq < 1 {
		return nil, fmt.Errorf("native: a catch-up gap's first_seq %v is no sequence from 1", fields["first_seq"])
	}
	return &CatchupGap{Kind: kind, FirstSeq: firstSeq}, nil
}

// jsonWholeNumber is a decoded JSON number as a whole number from 0 to JSONSequenceMax, the range
// a JavaScript number holds exactly, so both languages read the same value.
func jsonWholeNumber(value any) (uint64, bool) {
	number, ok := value.(float64)
	if !ok || number < 0 || number > JSONSequenceMax || number != math.Trunc(number) {
		return 0, false
	}
	return uint64(number), true
}
