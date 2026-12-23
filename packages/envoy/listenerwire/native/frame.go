package native

import (
	"encoding/json"
	"errors"
	"fmt"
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
	Subject string `json:"subject"`
	// MailboxSession and MailboxContext are the session and context a session mailbox's subject
	// names: the context's own mailbox, another of its session's, or, in an inherited read's
	// catch-up frame, a predecessor's. A role mailbox's frame names neither.
	MailboxSession string `json:"mailbox_session,omitempty"`
	MailboxContext string `json:"mailbox_context,omitempty"`
	Sequence       uint64 `json:"sequence,string"`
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
	RolePredecessor *uint64 `json:"role_predecessor,omitempty,string"`
	// GapBefore is the read's retention gap that a session catch-up frame carries on the first
	// copy the read returns above the context's accounted_seq (Envoy-Gap-Kind: retention and
	// Envoy-Gap-First-Seq), which the library reports before it hands Item, the copy, to its host.
	GapBefore *FrameGap `json:"gap_before,omitempty"`
	Item      FrameItem `json:"item"`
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

// FrameItem is what a frame carries: a data copy (ItemTypeCopy), a registration, rebuild or
// refusal marker (ItemTypeMarker), a registration marker with its registration's resolved pair
// (MarkerSource), a refusal marker with its refusals (Refusal), or a gap (ItemTypeGap).
type FrameItem struct {
	Type         string         `json:"type"`
	Copy         *FrameCopy     `json:"copy,omitempty"`
	Marker       string         `json:"marker,omitempty"`
	MarkerSource *MarkerSource  `json:"marker_source,omitempty"`
	Refusal      *RefusedCopies `json:"refusal,omitempty"`
	Gap          *FrameGap      `json:"gap,omitempty"`
}

// MarkerSource is the resolved pair a registration marker carries, the pair ResolveRegistration
// returns for its registration: a position in ENVOY_NOTIFICATIONS, from the marker's
// Envoy-Source-Stream-Id and Envoy-Source-Seq. The marker's id derives from that pair, so a library
// knows the marker of its registration in force by it.
type MarkerSource struct {
	StreamID string `json:"stream_id"`
	Seq      uint64 `json:"seq,string"`
}

// RefusedCopies is what a refusal marker reports for its mailbox, and no refused message: how many
// copies to the mailbox fan-out refused since the session last handled a refusal marker there
// (Count, from Envoy-Refusal-Count), the times of the first and the latest of them in milliseconds
// since the Unix epoch (FirstMs and LastMs, from Envoy-Refusal-First and Envoy-Refusal-Last), and
// the limit the latest hit (Limit, from Envoy-Refusal-Limit, one of refusalLimits). The marker's id
// derives from its mailbox subject, Count and FirstMs (FanoutMarkerID), so a library computes it
// from either frame of the marker. The TypeScript twin is MarkerRefusal.
type RefusedCopies struct {
	Count   uint64 `json:"count,string"`
	FirstMs int64  `json:"first_ms,string"`
	LastMs  int64  `json:"last_ms,string"`
	Limit   string `json:"limit"`
}

// FrameCopy is a data copy as a frame carries it. A session copy names its source and its
// Envoy-Session-Contexts, which every session copy carries; a role copy names neither.
type FrameCopy struct {
	PublicationDigest string   `json:"publication_digest"`
	OriginSubject     string   `json:"origin_subject"`
	OriginProject     string   `json:"origin_project"`
	SourceStreamID    string   `json:"source_stream_id,omitempty"`
	SourceSeq         *uint64  `json:"source_seq,omitempty,string"`
	SessionContexts   []string `json:"session_contexts,omitempty"`
}

// FrameGap is a gap as a frame carries it, which names no publication digest, so no reader can
// take it for a handled message. A session mailbox's gap names only its kind, but for a
// context_unknown gap, which also names the context it reports by its ctx (Context, from
// Envoy-Gap-Context) and its loss identity (Loss, from Envoy-Gap-Loss), whose record key
// (GapLossRecordKey) the report is kept under. A session catch-up frame's retention gap before its
// copy (Frame.GapBefore) names its kind and FirstSeq, the copy's own sequence, and so does the
// withheld gap a session catch-up frame stands as, as its Item, in the place of a copy that
// catch-up withholds, FirstSeq being the withheld copy's sequence. A role gap names its form and
// its gap digest: a scalar gap its covered sequence (a lost gap's is its own marker's sequence), a
// range gap the descriptor's interval (From, Through].
type FrameGap struct {
	Kind       string  `json:"kind"`
	Form       string  `json:"form,omitempty"`
	FirstSeq   *uint64 `json:"first_seq,omitempty,string"`
	CoveredSeq *uint64 `json:"covered_seq,omitempty,string"`
	From       *uint64 `json:"from,omitempty,string"`
	Through    *uint64 `json:"through,omitempty,string"`
	Digest     string  `json:"digest,omitempty"`
	Context    string  `json:"context,omitempty"`
	Loss       string  `json:"loss,omitempty"`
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
	// lossHeaders are the headers a context_unknown gap marker alone carries.
	lossHeaders = []string{HeaderGapContext, HeaderGapLoss}
	gapHeaders  = append([]string{HeaderGapKind, HeaderGapSeq, HeaderGapFrom, HeaderGapThrough}, lossHeaders...)
	// refusalHeaders are the headers a refusal marker alone carries.
	refusalHeaders = []string{HeaderRefusalCount, HeaderRefusalFirst, HeaderRefusalLast, HeaderRefusalLimit}
	// gapBeforeForbidden are gapHeaders but Envoy-Gap-Kind, which a data copy's frame carries for
	// the read's retention gap (Frame.GapBefore).
	gapBeforeForbidden = gapHeaders[1:]
	// itemHeaders are the stored copy's Envoy- headers a service frame carries over, in the order
	// it writes them.
	itemHeaders = slices.Concat([]string{
		HeaderPublicationDigest,
		HeaderOriginSubject,
		HeaderOriginProject,
		HeaderSourceStreamID,
		HeaderSourceSeq,
		HeaderSessionContexts,
		HeaderRolePredecessor,
		HeaderMarker,
	}, gapHeaders, refusalHeaders)
	// withheldForbidden are itemHeaders but Envoy-Gap-Kind: a withheld gap names none of the
	// withheld copy's own headers, so no origin, publication digest, session contexts or source
	// reaches its reader.
	withheldForbidden = slices.DeleteFunc(slices.Clone(itemHeaders), func(name string) bool { return name == HeaderGapKind })
	copyOnlyHeaders   = []string{HeaderOriginSubject, HeaderOriginProject, HeaderSourceStreamID, HeaderSourceSeq, HeaderSessionContexts}
	// registrationForbiddenHeaders are copyOnlyHeaders but the source pair, in which a registration
	// marker carries its registration's resolved pair.
	registrationForbiddenHeaders = []string{HeaderOriginSubject, HeaderOriginProject, HeaderSessionContexts}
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

// parseRoleRequest reads Envoy-Frame-Request of a role frame: a role lease's holder, which is a
// session of the native path (ValidNativeSessionID), and its epoch pair.
func parseRoleRequest(value string) (*RoleFrameRequest, bool) {
	parts := strings.Split(value, ".")
	if len(parts) != 3 || !ValidNativeSessionID(parts[0]) {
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

// rolePredecessor reads a role mailbox item's Envoy-Role-Predecessor into f, below f's sequence,
// and refuses the header on a session mailbox's item.
func (r *frameReader) rolePredecessor(f *Frame) error {
	if f.Mailbox != MailboxKindRole {
		return r.forbid(HeaderRolePredecessor)
	}
	predecessor, err := r.requiredSequence(HeaderRolePredecessor)
	if err != nil {
		return err
	}
	if predecessor >= f.Sequence {
		return refusal(RefusalInvalidHeader, HeaderRolePredecessor)
	}
	f.RolePredecessor = &predecessor
	return nil
}

// gapBefore reads the read's retention gap a session catch-up frame of a data copy carries into
// f, and none where the frame carries neither of its headers: Envoy-Gap-Kind: retention with
// Envoy-Gap-First-Seq, which is f's own Nats-Sequence, since the gap comes before the first copy
// the read returns above the context's accounted_seq. Either header alone, another kind or another
// sequence is refused.
func (r *frameReader) gapBefore(f *Frame) error {
	if !r.has(HeaderGapKind) && !r.has(HeaderGapFirstSeq) {
		return nil
	}
	if _, err := r.requiredValue(HeaderGapKind, func(value string) bool { return value == GapKindRetention }); err != nil {
		return err
	}
	firstSeq, err := r.requiredSequence(HeaderGapFirstSeq)
	if err != nil {
		return err
	}
	if firstSeq != f.Sequence {
		return refusal(RefusalInvalidHeader, HeaderGapFirstSeq)
	}
	f.GapBefore = &FrameGap{Kind: GapKindRetention, FirstSeq: &firstSeq}
	return nil
}

// withheld reads the withheld gap a session catch-up frame stands as, in the place of a copy of
// the context's own mailbox that catch-up withholds: Envoy-Gap-Kind: withheld with
// Envoy-Gap-First-Seq, f's own Nats-Sequence, which is the withheld copy's, none of the stored
// copy's own Envoy- headers and an empty body. Another sequence, any of those headers or a body is
// refused.
func (r *frameReader) withheld(f *Frame, body []byte) (FrameItem, error) {
	if err := r.forbid(withheldForbidden...); err != nil {
		return FrameItem{}, err
	}
	firstSeq, err := r.requiredSequence(HeaderGapFirstSeq)
	if err != nil {
		return FrameItem{}, err
	}
	if firstSeq != f.Sequence {
		return FrameItem{}, refusal(RefusalInvalidHeader, HeaderGapFirstSeq)
	}
	if len(body) > 0 {
		return FrameItem{}, refusal(RefusalForbiddenBody, HeaderGapKind)
	}
	return FrameItem{Type: ItemTypeGap, Gap: &FrameGap{Kind: GapKindWithheld, FirstSeq: &firstSeq}}, nil
}

// item reads the item the stored copy's Envoy- headers describe, in f's mailbox, with body, its
// message's. No item but a refusal marker carries a refusal header.
func (r *frameReader) item(f *Frame, body []byte) (FrameItem, error) {
	marker, isMarker := r.headers[HeaderMarker]
	if marker != MarkerRefusal {
		if err := r.forbid(refusalHeaders...); err != nil {
			return FrameItem{}, err
		}
	}
	if !isMarker {
		return r.copyItem(f)
	}
	// A role mailbox holds role copies and the role service's gap markers; registration, rebuild,
	// term and refusal markers are fan-out's, in session mailboxes.
	if !slices.Contains(markerKinds, marker) || (f.Mailbox == MailboxKindRole && marker != MarkerGap) {
		return FrameItem{}, refusal(RefusalInvalidHeader, HeaderMarker)
	}
	// A registration marker names its registration's resolved pair, a position in
	// ENVOY_NOTIFICATIONS; no other marker names a source.
	forbidden := copyOnlyHeaders
	if marker == MarkerRegistration {
		forbidden = registrationForbiddenHeaders
	}
	if err := r.forbid(forbidden...); err != nil {
		return FrameItem{}, err
	}
	// A role gap marker may keep the digest its id is made from; no other marker names one.
	if f.Mailbox == MailboxKindRole {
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
		item := FrameItem{Type: ItemTypeMarker, Marker: marker}
		switch marker {
		case MarkerRegistration:
			source, err := r.markerSource()
			if err != nil {
				return FrameItem{}, err
			}
			item.MarkerSource = source
		case MarkerRefusal:
			refused, err := r.refusedCopies(body)
			if err != nil {
				return FrameItem{}, err
			}
			item.Refusal = refused
		}
		return item, nil
	}
	gap, err := r.gap(f)
	if err != nil {
		return FrameItem{}, err
	}
	return FrameItem{Type: ItemTypeGap, Gap: gap}, nil
}

// markerSource reads a registration marker's Envoy-Source-Stream-Id and Envoy-Source-Seq, its
// registration's resolved pair in ENVOY_NOTIFICATIONS, at a sequence above 0.
func (r *frameReader) markerSource() (*MarkerSource, error) {
	streamID, err := r.requiredValue(HeaderSourceStreamID, ValidStreamID)
	if err != nil {
		return nil, err
	}
	seq, err := r.requiredSequence(HeaderSourceSeq)
	if err != nil {
		return nil, err
	}
	if seq < 1 {
		return nil, refusal(RefusalInvalidHeader, HeaderSourceSeq)
	}
	return &MarkerSource{StreamID: streamID, Seq: seq}, nil
}

// refusedCopies reads a refusal marker's refusals: Envoy-Refusal-Count, a sequence above 0;
// Envoy-Refusal-First and Envoy-Refusal-Last, each a time parseRefusalTime reads, the latest no
// earlier than the first; and Envoy-Refusal-Limit, one of refusalLimits. The marker is no link of
// its mailbox's predecessor chain and has an empty body, so Envoy-Mailbox-Predecessor, a missing
// header, any other value and a body are refused.
func (r *frameReader) refusedCopies(body []byte) (*RefusedCopies, error) {
	if err := r.forbid(HeaderMailboxPredecessor); err != nil {
		return nil, err
	}
	count, err := r.requiredSequence(HeaderRefusalCount)
	if err != nil {
		return nil, err
	}
	if count < 1 {
		return nil, refusal(RefusalInvalidHeader, HeaderRefusalCount)
	}
	firstMs, err := r.refusalTime(HeaderRefusalFirst)
	if err != nil {
		return nil, err
	}
	lastMs, err := r.refusalTime(HeaderRefusalLast)
	if err != nil {
		return nil, err
	}
	if lastMs < firstMs {
		return nil, refusal(RefusalInvalidHeader, HeaderRefusalLast)
	}
	limit, err := r.requiredValue(HeaderRefusalLimit, func(value string) bool { return slices.Contains(refusalLimits, value) })
	if err != nil {
		return nil, err
	}
	if len(body) > 0 {
		return nil, refusal(RefusalForbiddenBody, HeaderMarker)
	}
	return &RefusedCopies{Count: count, FirstMs: firstMs, LastMs: lastMs, Limit: limit}, nil
}

func (r *frameReader) refusalTime(name string) (int64, error) {
	value, err := r.required(name)
	if err != nil {
		return 0, err
	}
	ms, ok := parseRefusalTime(value)
	if !ok {
		return 0, refusal(RefusalInvalidHeader, name)
	}
	return ms, nil
}

// parseRefusalTime is the time an Envoy-Refusal-First or Envoy-Refusal-Last value names, in
// milliseconds since the Unix epoch, and false for anything but 0 or a decimal with no sign and no
// leading zero, at most RefusalTimeMaxMs.
func parseRefusalTime(value string) (int64, bool) {
	ms, ok := ParseSequence(value)
	if !ok || ms > RefusalTimeMaxMs {
		return 0, false
	}
	return int64(ms), true
}

// copyItem reads a data copy. It carries no gap header but the retention gap's Envoy-Gap-Kind,
// where its frame carries one (Frame.GapBefore).
func (r *frameReader) copyItem(f *Frame) (FrameItem, error) {
	forbidden := gapHeaders
	if f.GapBefore != nil {
		forbidden = gapBeforeForbidden
	}
	if err := r.forbid(forbidden...); err != nil {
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
	if f.Mailbox == MailboxKindRole {
		if err := r.forbid(HeaderSourceStreamID, HeaderSourceSeq, HeaderSessionContexts); err != nil {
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
	contexts, err := r.required(HeaderSessionContexts)
	if err != nil {
		return FrameItem{}, err
	}
	if copy.SessionContexts, err = sessionContextsOf(contexts, f.Subject); err != nil {
		return FrameItem{}, err
	}
	return FrameItem{Type: ItemTypeCopy, Copy: &copy}, nil
}

// sessionContextsOf reads a session copy's Envoy-Session-Contexts on a frame of subject: a value
// ParseSessionContextsHeader reads under the largest cap, since a frame names no deployment's
// cap, that names the mailbox's own context, as fan-out writes it.
func sessionContextsOf(value, subject string) ([]string, error) {
	contexts, err := ParseSessionContextsHeader(value, SessionContextsMaxIDs)
	_, ctx, ok := parseSessionMailbox(subject)
	if err != nil || !ok || !slices.Contains(contexts, ctx) {
		return nil, refusal(RefusalInvalidHeader, HeaderSessionContexts)
	}
	return contexts, nil
}

func (r *frameReader) gap(f *Frame) (*FrameGap, error) {
	kinds := roleGapKinds
	if f.Mailbox == MailboxKindSession {
		kinds = sessionGapKinds
	}
	kind, err := r.requiredValue(HeaderGapKind, func(value string) bool { return slices.Contains(kinds, value) })
	if err != nil {
		return nil, err
	}
	if f.Mailbox == MailboxKindSession {
		if err := r.forbid(HeaderGapSeq, HeaderGapFrom, HeaderGapThrough); err != nil {
			return nil, err
		}
		if kind != GapKindContextUnknown {
			if err := r.forbid(lossHeaders...); err != nil {
				return nil, err
			}
			return &FrameGap{Kind: kind}, nil
		}
		ctx, err := r.requiredValue(HeaderGapContext, ValidGapContextHeader)
		if err != nil {
			return nil, err
		}
		loss, err := r.requiredValue(HeaderGapLoss, ValidGapLossHeader)
		if err != nil {
			return nil, err
		}
		return &FrameGap{Kind: kind, Context: ctx, Loss: loss}, nil
	}
	if err := r.forbid(lossHeaders...); err != nil {
		return nil, err
	}
	if kind == GapKindLost {
		// A lost marker stands for a message outside the current history: its own sequence is the
		// only current coordinate, never the old one.
		if err := r.forbid(HeaderGapSeq, HeaderGapFrom, HeaderGapThrough); err != nil {
			return nil, err
		}
		return scalarGap(kind, f.Subject, f.MailboxStreamID, f.Sequence)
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
		digest, err := GapRangeDigest(f.Subject, f.MailboxStreamID, from, through)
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
	if covered < 1 || covered > f.Sequence {
		return nil, refusal(RefusalInvalidHeader, HeaderGapSeq)
	}
	return scalarGap(kind, f.Subject, f.MailboxStreamID, covered)
}

func scalarGap(kind, subject, streamID string, covered uint64) (*FrameGap, error) {
	digest, err := GapDigest(subject, streamID, covered)
	if err != nil {
		return nil, err
	}
	return &FrameGap{Kind: kind, Form: GapFormScalar, CoveredSeq: &covered, Digest: digest}, nil
}

func (r *frameReader) frame(body []byte) (Frame, error) {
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
	if f.Mailbox == MailboxKindSession {
		f.MailboxSession, f.MailboxContext, _ = parseSessionMailbox(f.Subject)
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
		if f.CatchupRequestID, err = r.requiredValue(HeaderFrameRequest, isRandomID); err != nil {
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
	if err := r.rolePredecessor(&f); err != nil {
		return f, err
	}
	// The first copy a session catch-up read returns above the context's accounted_seq may carry
	// the read's retention gap, which the frame gives before its copy, and a session catch-up frame
	// may stand as a withheld gap in the place of a copy; no other frame or item carries
	// Envoy-Gap-First-Seq.
	sessionCatchup := f.Kind == FrameKindCatchup && f.Mailbox == MailboxKindSession
	if sessionCatchup && r.headers[HeaderGapKind] == GapKindWithheld {
		if f.Item, err = r.withheld(&f, body); err != nil {
			return f, err
		}
		return f, nil
	}
	if _, isMarker := r.headers[HeaderMarker]; sessionCatchup && !isMarker {
		if err := r.gapBefore(&f); err != nil {
			return f, err
		}
	}
	if f.GapBefore == nil {
		if err := r.forbid(HeaderGapFirstSeq); err != nil {
			return f, err
		}
	}
	if f.Item, err = r.item(&f, body); err != nil {
		return f, err
	}
	// A live role frame's predecessor is its copy's stored one, which witnesses stored order.
	if f.Kind == FrameKindRole && f.LastSequence != *f.RolePredecessor {
		return f, refusal(RefusalInvalidHeader, HeaderNatsLastSequence)
	}
	return f, nil
}

// DecodeFrame is the frame a received message's headers (a nats.Header) and body describe, or a
// *FrameError refusing it. A frame with no Envoy-Frame is republished: it may carry the stored
// copy's Nats-TTL, Nats-Msg-Id and expectations, and no Envoy-Frame-Request. A service frame
// carries Envoy-Frame (catchup or role) and its request, and none of those four. Every frame
// carries Nats-Stream ENVOY_MAILBOXES, a mailbox Nats-Subject, Nats-Sequence, Nats-Time-Stamp,
// Nats-Last-Sequence and Envoy-Mailbox-Stream-Id; a role mailbox's item its Envoy-Role-Predecessor,
// which a live role frame's Nats-Last-Sequence equals. A session mailbox's frame gives the session
// and context its Nats-Subject names, as MailboxSession and MailboxContext, which a predecessor's
// mailbox in an inherited read's frame names too; whether the context may read that mailbox is
// AcceptFrameMailbox's to decide. A session catch-up frame of a data copy may carry the read's
// retention gap, Envoy-Gap-Kind: retention with Envoy-Gap-First-Seq equal to its own
// Nats-Sequence, which it gives as GapBefore, before its Item; either header alone is refused. A
// session catch-up frame may instead stand as a withheld gap in the place of a copy catch-up
// withholds, Envoy-Gap-Kind: withheld with Envoy-Gap-First-Seq equal to its own Nats-Sequence and
// none of the copy's own Envoy- headers, which it gives as its Item, a gap at that sequence;
// withheld on any other frame is refused, and so is a body on a withheld gap
// (RefusalForbiddenBody). A refusal marker is a session mailbox's alone, republished or in a
// session catch-up frame: it carries its four Envoy-Refusal- headers, which no other item carries,
// and neither Envoy-Mailbox-Predecessor nor a body (RefusalForbiddenBody), and it gives them as its
// Item's Refusal. The body is judged for those two alone: a copy's body is its envelope, which the
// envelope's decoder reads. A header of neither family is refused; an Envoy- header the contract
// does not name is passed over, so a writer can add one without breaking a deployed reader.
func DecodeFrame(headers map[string][]string, body []byte) (Frame, error) {
	r, err := newFrameReader(headers)
	if err != nil {
		return Frame{}, err
	}
	return r.frame(body)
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
	// RetentionGap says a catch-up frame carries the read's retention gap: it is a session copy's,
	// the first the read returns above the context's accounted_seq, of a read that reports one.
	RetentionGap bool
	// Withheld says a catch-up frame stands as a withheld gap in the place of Stored, a copy of the
	// context's own mailbox that catch-up withholds because the context's token no longer lists the
	// copy's project.
	Withheld bool
	// Holder, HolderGeneration and HolderEpoch are a role frame's lease holder and epoch pair.
	Holder           string
	HolderGeneration uint64
	HolderEpoch      uint64
}

// BuildServiceFrame is the header block of a service frame of in.Stored, in this order:
// Nats-Stream ENVOY_MAILBOXES, Nats-Subject, Nats-Sequence, Nats-Time-Stamp, Nats-Last-Sequence,
// Envoy-Mailbox-Stream-Id (the read stream's), Envoy-Frame, Envoy-Frame-Request, then the stored
// copy's own Envoy- headers this contract names, unchanged, in itemHeaders' order, a session
// copy's Envoy-Session-Contexts and a refusal marker's Envoy-Refusal- headers among them, and
// last, on a catch-up frame that carries the read's retention gap (RetentionGap), Envoy-Gap-Kind:
// retention and Envoy-Gap-First-Seq, the copy's own sequence. A catch-up frame that stands as a
// withheld gap (Withheld) carries none of the stored copy's Envoy- headers and ends with
// Envoy-Gap-Kind: withheld and Envoy-Gap-First-Seq, the withheld copy's sequence; its message has
// an empty body. A catch-up frame's Nats-Last-Sequence is the request chain's previous frame; a
// role frame's is the copy's stored Envoy-Role-Predecessor, so a role frame of a copy without one
// is refused. The stored copy's Nats- headers and its own Envoy-Mailbox-Stream-Id are not carried,
// nor an Envoy- header the contract does not name, so the block keeps ServiceFrameHeaderMaxBytes
// of the cap the copy was written under. A stored copy the frame's decoder would refuse is refused
// here with the same *FrameError, and so is a retention gap or a withheld gap on any frame but a
// catch-up frame of a session mailbox's data copy: a withheld gap in the place of a role mailbox's
// copy is refused for its Nats-Subject, and one in the place of a marker for its Envoy-Marker.
func BuildServiceFrame(in ServiceFrame) (Headers, error) {
	stored, err := newFrameReader(in.Stored.Headers)
	if err != nil {
		return nil, err
	}
	var lastSequence uint64
	var request string
	switch in.Kind {
	case FrameKindCatchup:
		if in.Holder != "" || in.HolderGeneration != 0 || in.HolderEpoch != 0 {
			return nil, errors.New("native: a catch-up frame names no role holder or epoch pair")
		}
		lastSequence, request = in.LastSequence, in.RequestID
	case FrameKindRole:
		if in.RequestID != "" || in.LastSequence != 0 || in.RetentionGap || in.Withheld {
			return nil, errors.New("native: a role frame's last sequence is its copy's stored predecessor, and it names no catch-up request, retention gap or withheld copy")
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
	sequence := FormatSequence(in.Stored.Sequence)
	headers := make(Headers, 0, 10+len(itemHeaders))
	headers = append(headers,
		HeaderField{HeaderNatsStream, MailboxStream},
		HeaderField{HeaderNatsSubject, in.Stored.Subject},
		HeaderField{HeaderNatsSequence, sequence},
		HeaderField{HeaderNatsTimeStamp, stamp},
		HeaderField{HeaderNatsLastSequence, FormatSequence(lastSequence)},
		HeaderField{HeaderMailboxStreamID, in.ReadStreamID},
		HeaderField{HeaderFrame, in.Kind},
		HeaderField{HeaderFrameRequest, request},
	)
	if in.Withheld {
		if mailboxKindOf(in.Stored.Subject) != MailboxKindSession {
			return nil, refusal(RefusalInvalidHeader, HeaderNatsSubject)
		}
		if err := stored.forbid(HeaderMarker); err != nil {
			return nil, err
		}
	} else {
		for _, name := range itemHeaders {
			if value, ok := stored.headers[name]; ok {
				headers = append(headers, HeaderField{name, value})
			}
		}
	}
	if in.RetentionGap {
		headers = append(headers, HeaderField{HeaderGapKind, GapKindRetention}, HeaderField{HeaderGapFirstSeq, sequence})
	}
	if in.Withheld {
		headers = append(headers, HeaderField{HeaderGapKind, GapKindWithheld}, HeaderField{HeaderGapFirstSeq, sequence})
	}
	// The frame's own reader takes the block as it is, refusing a name the stored copy and a gap,
	// or the two gaps, both write. The builder writes headers alone, and a withheld gap's and a
	// refusal marker's bodies are empty.
	built, err := newFrameReader(headers.Map())
	if err != nil {
		return nil, err
	}
	if _, err := built.frame(nil); err != nil {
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

// DecodeCatchupGap reads a catch-up answer's gap from its JSON, which CheckJSONText takes: nil
// for null, else {kind, first_seq} with a kind of catchupGapKinds and a first sequence from 1 to
// JSONSequenceMax (WholeNumber).
func DecodeCatchupGap(raw []byte) (*CatchupGap, error) {
	if err := CheckJSONText(raw); err != nil {
		return nil, fmt.Errorf("native: a catch-up gap: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("native: a catch-up gap is null or an object: %w", err)
	}
	if fields == nil {
		return nil, nil
	}
	var kind string
	if json.Unmarshal(fields["kind"], &kind) != nil || !slices.Contains(catchupGapKinds, kind) {
		return nil, fmt.Errorf("native: a catch-up gap's kind %s is none of %v", fields["kind"], catchupGapKinds)
	}
	firstSeq, ok := WholeNumber(fields["first_seq"], JSONSequenceMax)
	if !ok || firstSeq < 1 {
		return nil, fmt.Errorf("native: a catch-up gap's first_seq %s is no sequence from 1", fields["first_seq"])
	}
	return &CatchupGap{Kind: kind, FirstSeq: firstSeq}, nil
}

// AppendCatchupGap appends gap as a catch-up answer and a stored-read page write it: null for no
// gap, else {"kind","first_seq"}. It refuses a kind outside catchupGapKinds and a first sequence
// past JSONSequenceMax; DecodeCatchupGap reads back what it writes.
func AppendCatchupGap(dst []byte, gap *CatchupGap) ([]byte, error) {
	if gap == nil {
		return append(dst, "null"...), nil
	}
	if !slices.Contains(catchupGapKinds, gap.Kind) {
		return nil, fmt.Errorf("native: %q is no catch-up gap kind", gap.Kind)
	}
	dst = append(AppendJSONString(append(dst, `{"kind":`...), gap.Kind), `,"first_seq":`...)
	dst, err := appendJSONSequence(dst, gap.FirstSeq)
	if err != nil {
		return nil, err
	}
	return append(dst, '}'), nil
}

// DecodeRestoredThrough reads a catch-up tail answer's restored_through (RestoredThroughField),
// the last sequence of ENVOY_MAILBOXES that a restore recovered while writers were held, from the
// restore's recovery record, so the library knows which copies the restore kept: every copy at or
// below it. A tail answer carries it only where its mailbox_stream_id is an identity that a restore
// created. The tail answer's decoder reads its identity and tail and passes them with the field's
// JSON text, raw, which is nil where the answer carries no such field, as for an identity no
// restore created: then it is nil. Otherwise it is a whole number from 0 to the tail, read from text
// CheckJSONText takes. A restored_through above the tail is refused, as is any other value, JSON
// null among them, and an identity ValidStreamID refuses.
func DecodeRestoredThrough(mailboxStreamID string, tail uint64, raw json.RawMessage) (*uint64, error) {
	if !ValidStreamID(mailboxStreamID) {
		return nil, fmt.Errorf("native: restored_through of %q, which is no stream identity", mailboxStreamID)
	}
	if raw == nil {
		return nil, nil
	}
	if err := CheckJSONText(raw); err != nil {
		return nil, fmt.Errorf("native: restored_through: %w", err)
	}
	restoredThrough, ok := WholeNumber(raw, JSONSequenceMax)
	if !ok {
		return nil, fmt.Errorf("native: restored_through %s is no whole number from 0 to %d", raw, uint64(JSONSequenceMax))
	}
	if restoredThrough > tail {
		return nil, fmt.Errorf("native: restored_through %d is above the tail %d", restoredThrough, tail)
	}
	return &restoredThrough, nil
}

// EncodeRestoredThrough is the JSON text of a tail answer's restored_through for an identity a
// restore created, which DecodeRestoredThrough takes back, refusing what it refuses: a
// restored_through above the tail, or an identity that is no stream identity.
func EncodeRestoredThrough(mailboxStreamID string, tail, restoredThrough uint64) ([]byte, error) {
	raw, err := appendJSONSequence(nil, restoredThrough)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeRestoredThrough(mailboxStreamID, tail, raw); err != nil {
		return nil, err
	}
	return raw, nil
}
