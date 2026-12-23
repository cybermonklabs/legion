package native

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// HeaderField is one header line: a name and one value.
type HeaderField struct {
	Name  string
	Value string
}

// Headers is one header block, in order. The copy and frame builders write one, which a vector
// compares byte for byte; Map gives the nats.Header a publish takes.
type Headers []HeaderField

// Map is h as a nats.Header holds it: each name to its values in order.
func (h Headers) Map() map[string][]string {
	m := make(map[string][]string, len(h))
	for _, field := range h {
		m[field.Name] = append(m[field.Name], field.Value)
	}
	return m
}

// A header block opens with headerPreamble, writes each header as its name, headerNameSeparator,
// its value and headerLineEnd, and ends with headerLineEnd.
const (
	headerPreamble      = "NATS/1.0\r\n"
	headerNameSeparator = ": "
	headerLineEnd       = "\r\n"
)

// headerLineBytes is the encoded bytes of one header line of name and a value of valueBytes bytes.
func headerLineBytes(name string, valueBytes int) int {
	return len(name) + len(headerNameSeparator) + valueBytes + len(headerLineEnd)
}

// EncodeHeaderBlock is the header block NATS sends for h: "NATS/1.0\r\n", one "Name: value\r\n"
// line for each field in order, then "\r\n". A name is printable ASCII without a colon; a value
// holds no carriage return or line feed.
func EncodeHeaderBlock(h Headers) ([]byte, error) {
	size := len(headerPreamble) + len(headerLineEnd)
	for _, field := range h {
		size += headerLineBytes(field.Name, len(field.Value))
	}
	block := make([]byte, 0, size)
	block = append(block, headerPreamble...)
	for _, field := range h {
		if !validHeaderName(field.Name) {
			return nil, fmt.Errorf("native: %q is no header name", field.Name)
		}
		if strings.ContainsAny(field.Value, "\r\n") {
			return nil, fmt.Errorf("native: header %s holds a line break", field.Name)
		}
		block = append(block, field.Name...)
		block = append(block, headerNameSeparator...)
		block = append(block, field.Value...)
		block = append(block, headerLineEnd...)
	}
	return append(block, headerLineEnd...), nil
}

func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		if c := name[i]; c < '!' || c > '~' || c == ':' {
			return false
		}
	}
	return true
}

// sessionContextsLineBytes is the encoded Envoy-Session-Contexts line of ids context ids: a value
// of 64 hex characters for each id and one separator between two, 65·ids − 1 bytes.
func sessionContextsLineBytes(ids int) int {
	return headerLineBytes(HeaderSessionContexts, ids*(digestHexLength+len(SessionContextsSeparator))-len(SessionContextsSeparator))
}

func checkContextCap(contextCap int) error {
	if contextCap < 1 || contextCap > SessionContextsMaxIDs {
		return fmt.Errorf("native: context cap %d is not from 1 to %d", contextCap, SessionContextsMaxIDs)
	}
	return nil
}

// FanoutCopyHeaderMaxBytes is the exact encoded maximum of a fan-out session copy's header block
// under a context cap: FanoutCopyHeaderBaseBytes, every line at its longest but
// Envoy-Session-Contexts, and the Envoy-Session-Contexts line of contextCap ids, whose value is 64
// hex characters for each id and a comma between two, 65·contextCap − 1 bytes, after the name and
// ": " and before "\r\n". So the bound is FanoutCopyHeaderBaseBytes + 26 + 65·contextCap − 1
// bytes, 26 being the line's name, separator and end. A cap outside 1 to SessionContextsMaxIDs,
// the most ids whose copy header still fits JetStream's header limit once republished, is refused.
func FanoutCopyHeaderMaxBytes(contextCap int) (int, error) {
	if err := checkContextCap(contextCap); err != nil {
		return 0, err
	}
	return FanoutCopyHeaderBaseBytes + sessionContextsLineBytes(contextCap), nil
}

// CopyHeaderMaxBytes is the exact encoded maximum of any copy's header block under a context cap:
// the larger of FanoutCopyHeaderMaxBytes(contextCap) and RoleCopyHeaderMaxBytes. With the source
// limit it sets ENVOY_MAILBOXES' max_msg_size (MailboxMaxMsgSize).
func CopyHeaderMaxBytes(contextCap int) (int, error) {
	fanout, err := FanoutCopyHeaderMaxBytes(contextCap)
	if err != nil {
		return 0, err
	}
	return max(fanout, RoleCopyHeaderMaxBytes), nil
}

// CopyHeaderFits reports whether a copy header block of size encoded bytes keeps the bound of
// contextCap (CopyHeaderMaxBytes); false for a cap that has no bound.
func CopyHeaderFits(size, contextCap int) bool {
	bound, err := CopyHeaderMaxBytes(contextCap)
	return err == nil && size <= bound
}

// SessionContextsHeaderValue is the Envoy-Session-Contexts value of contexts: each context id
// once, in bytewise order, joined by SessionContextsSeparator. It refuses no id, an id that is not
// 64 lowercase hexadecimal characters, an id named twice, more ids than contextCap, and a cap
// outside 1 to SessionContextsMaxIDs.
func SessionContextsHeaderValue(contexts []string, contextCap int) (string, error) {
	if err := checkContextCap(contextCap); err != nil {
		return "", err
	}
	if len(contexts) < 1 || len(contexts) > contextCap {
		return "", fmt.Errorf("native: %d context ids, not from 1 to the cap %d", len(contexts), contextCap)
	}
	for _, ctx := range contexts {
		if !ValidContextID(ctx) {
			return "", fmt.Errorf("native: %q is no context id", ctx)
		}
	}
	sorted := slices.Sorted(slices.Values(contexts))
	for i := 1; i < len(sorted); i++ {
		if sorted[i] == sorted[i-1] {
			return "", fmt.Errorf("native: context id %s is named twice", sorted[i])
		}
	}
	return strings.Join(sorted, SessionContextsSeparator), nil
}

// ParseSessionContextsHeader is the context ids an Envoy-Session-Contexts value names. It refuses
// a value SessionContextsHeaderValue does not write under contextCap (an empty value, an id of
// another length or alphabet, a repeated id, ids out of bytewise order, more ids than the cap) and
// a cap outside 1 to SessionContextsMaxIDs.
func ParseSessionContextsHeader(value string, contextCap int) ([]string, error) {
	if err := checkContextCap(contextCap); err != nil {
		return nil, err
	}
	contexts := strings.Split(value, SessionContextsSeparator)
	if len(contexts) > contextCap {
		return nil, fmt.Errorf("native: %s names %d context ids, past the cap %d", HeaderSessionContexts, len(contexts), contextCap)
	}
	for i, ctx := range contexts {
		if !ValidContextID(ctx) || (i > 0 && contexts[i-1] >= ctx) {
			return nil, fmt.Errorf("native: %s %q is not context ids once each in bytewise order", HeaderSessionContexts, value)
		}
	}
	return contexts, nil
}

// FormatSequence is a sequence's header value: decimal, no sign and no leading zero.
func FormatSequence(seq uint64) string {
	return strconv.FormatUint(seq, 10)
}

// ParseSequence is the sequence a header value names, and false for anything but
// FormatSequence's form. strconv.ParseUint in base 10 refuses a sign and every other non-digit,
// so only a leading zero is refused here.
func ParseSequence(value string) (uint64, bool) {
	if len(value) > 1 && value[0] == '0' {
		return 0, false
	}
	seq, err := strconv.ParseUint(value, 10, 64)
	return seq, err == nil
}

// MailboxPredecessor is an Envoy-Mailbox-Predecessor value: the sequence of the message stored
// before a write on its mailbox subject, and that message's write time in milliseconds since the
// Unix epoch.
type MailboxPredecessor struct {
	Seq    uint64
	UnixMs int64
}

// FormatMailboxPredecessor is p's Envoy-Mailbox-Predecessor value, "<sequence> <unix
// milliseconds>". It refuses a sequence of 0 and a write time below 0 or past
// MailboxPredecessorTimeMaxMs. The TypeScript twin is formatMailboxPredecessor.
func FormatMailboxPredecessor(p MailboxPredecessor) (string, error) {
	if p.Seq == 0 {
		return "", errors.New("native: a predecessor's sequence is above 0")
	}
	if p.UnixMs < 0 || p.UnixMs > MailboxPredecessorTimeMaxMs {
		return "", fmt.Errorf("native: %d ms is no stored time", p.UnixMs)
	}
	return FormatSequence(p.Seq) + " " + strconv.FormatInt(p.UnixMs, 10), nil
}

// ParseMailboxPredecessor is the predecessor an Envoy-Mailbox-Predecessor value names, and false
// for any text FormatMailboxPredecessor does not write: another separator or more than one, a
// sign, a leading zero, a sequence of 0, or a number past its range
// (mailboxPredecessorPattern). A reader answers unavailable for a value it refuses. The
// TypeScript twin is parseMailboxPredecessor.
func ParseMailboxPredecessor(value string) (MailboxPredecessor, bool) {
	match := mailboxPredecessorPattern.FindStringSubmatch(value)
	if match == nil {
		return MailboxPredecessor{}, false
	}
	seq, err := strconv.ParseUint(match[1], 10, 64)
	if err != nil {
		return MailboxPredecessor{}, false
	}
	ms, err := strconv.ParseInt(match[2], 10, 64)
	if err != nil || ms > MailboxPredecessorTimeMaxMs {
		return MailboxPredecessor{}, false
	}
	return MailboxPredecessor{Seq: seq, UnixMs: ms}, true
}

var (
	unixEpoch   = time.Unix(0, 0)
	latestStore = time.Unix(0, math.MaxInt64)
)

// FormatNatsTimeStamp is t as NATS writes Nats-Time-Stamp on a republish: time.RFC3339Nano in
// UTC (canonicalTime), so the fraction drops its trailing zeros and is left out when it is zero.
// The time is from the Unix epoch to the largest a signed 64-bit nanosecond count holds, as a
// stream stores it.
func FormatNatsTimeStamp(t time.Time) (string, error) {
	if t.Before(unixEpoch) || t.After(latestStore) {
		return "", fmt.Errorf("native: %s is no stored time", t)
	}
	return canonicalTime(t), nil
}

// ParseNatsTimeStamp is the time a Nats-Time-Stamp names, and false for any text
// FormatNatsTimeStamp does not write.
func ParseNatsTimeStamp(value string) (time.Time, bool) {
	t, err := parseCanonicalTime(value)
	if err != nil || t.Before(unixEpoch) || t.After(latestStore) {
		return time.Time{}, false
	}
	return t, true
}

// ValidStreamID reports whether value is a mailbox or source stream identity: 1 to
// StreamIDMaxBytes letters, digits, '.', '_' or '-', none of which a header value or a JSON
// string escapes.
func ValidStreamID(value string) bool {
	return streamIDPattern.MatchString(value)
}

// ValidGapContextHeader reports whether value is an Envoy-Gap-Context value: a context id, exactly
// 64 lowercase hexadecimal characters.
func ValidGapContextHeader(value string) bool {
	return ValidContextID(value)
}

// ValidGapLossHeader reports whether value is an Envoy-Gap-Loss value: exactly 64 lowercase
// hexadecimal characters.
func ValidGapLossHeader(value string) bool {
	return isDigestHex(value)
}

// validOriginSubject reports whether value is an Envoy-Origin-Subject: a subject of at most
// SubjectMaxBytes bytes whose every token ValidSubjectToken takes.
func validOriginSubject(value string) bool {
	if value == "" || len(value) > SubjectMaxBytes {
		return false
	}
	for token := range strings.SplitSeq(value, ".") {
		if !ValidSubjectToken(token) {
			return false
		}
	}
	return true
}

// validOriginProject reports whether value is an Envoy-Origin-Project: empty for a source of no
// project, else a project key.
func validOriginProject(value string) bool {
	return value == "" || projectKeyPattern.MatchString(value)
}

// mailboxKindOf is the mailbox kind of a mailbox subject, and "" for any other subject: a session
// context's mailbox (parseSessionMailbox) or a role mailbox
// notifications.envoy.mailbox.role.<project>.<role> of at most SubjectMaxBytes bytes.
func mailboxKindOf(subject string) string {
	if _, _, ok := parseSessionMailbox(subject); ok {
		return MailboxKindSession
	}
	rest, found := strings.CutPrefix(subject, RoleMailboxPrefix)
	if !found || len(subject) > SubjectMaxBytes {
		return ""
	}
	project, role, ok := strings.Cut(rest, ".")
	if !ok || !ValidSubjectToken(project) || !ValidSubjectToken(role) {
		return ""
	}
	return MailboxKindRole
}

// FanoutCopy is a fan-out session copy: the source as fan-out read it, and where the copy goes.
type FanoutCopy struct {
	// SourceSubject is the source's subject, its original destination: Envoy-Origin-Subject and
	// the digest's destination subject.
	SourceSubject  string
	SourceStreamID string
	SourceSeq      uint64
	// Sender and PublicationID are the source's stated sender and publication id
	// (ComputePublicationDigest).
	Sender        string
	PublicationID PublicationID
	// OriginProject is the project fan-out resolved for the source, "" for none.
	OriginProject   string
	MailboxSubject  string
	MailboxStreamID string
	// SessionContexts is the context ids of the copy's session that fan-out copies the source to,
	// the mailbox's own among them, and ContextCap the deployment's context cap, which they keep.
	SessionContexts []string
	ContextCap      int
	// FencePartition is the partition whose mailbox fence the publish checks, at FenceSeq.
	FencePartition uint64
	FenceSeq       uint64
	// Nonce is the retry nonce fan-out recorded before a publish under its copy id and a nonce:
	// 32 lowercase hex characters, or "" for none.
	Nonce string
}

// RoleCopy is a role copy the role service stores on a role mailbox.
type RoleCopy struct {
	// OriginSubject is the send's original destination subject.
	OriginSubject   string
	Sender          string
	PublicationID   PublicationID
	OriginProject   string
	MailboxSubject  string
	MailboxStreamID string
	// Predecessor is the role mailbox subject's last sequence, which the publish expects and the
	// copy stores as its predecessor; 0 when the subject holds none.
	Predecessor uint64
}

func checkCopyCommon(originSubject, originProject, mailboxStreamID string) error {
	switch {
	case !validOriginSubject(originSubject):
		return errors.New("native: the origin subject is no subject")
	case !validOriginProject(originProject):
		return errors.New("native: the origin project is neither empty nor a project key")
	case !ValidStreamID(mailboxStreamID):
		return errors.New("native: the mailbox stream id is no stream id")
	}
	return nil
}

// appendFanoutWriterHeaders appends to headers the lines every fan-out write opens with, the lines
// NATS reads, in this order: Nats-TTL ttl (FanoutCopyTTL, or RefusalMarkerTTL on a refusal
// marker), Nats-Msg-Id FanoutMsgIDPrefix and id (with ":" and the nonce on a retry under a nonce),
// and the mailbox fence's Nats-Expected-Last-Subject-Sequence (fenceSeq) and
// Nats-Expected-Last-Subject-Sequence-Subject (MailboxFenceSubject of fencePartition). A copy and
// a marker share them, so both carry them in one order and form.
func appendFanoutWriterHeaders(headers Headers, ttl, id, nonce string, fencePartition, fenceSeq uint64) Headers {
	msgID := FanoutMsgIDPrefix + id
	if nonce != "" {
		msgID += ":" + nonce
	}
	return append(headers,
		HeaderField{HeaderNatsTTL, ttl},
		HeaderField{HeaderNatsMsgID, msgID},
		HeaderField{HeaderNatsExpectedLastSubjectSequence, FormatSequence(fenceSeq)},
		HeaderField{HeaderNatsExpectedLastSubjectSequenceSubject, MailboxFenceSubject(fencePartition)},
	)
}

// BuildFanoutCopyHeader is the header block fan-out writes on a session copy, in this order:
// Nats-TTL FanoutCopyTTL, Nats-Msg-Id FanoutMsgIDPrefix and the copy id (with ":" and the nonce
// on a retry under a nonce), the mailbox fence's Nats-Expected-Last-Subject-Sequence and
// Nats-Expected-Last-Subject-Sequence-Subject, Envoy-Publication-Digest, Envoy-Origin-Subject,
// Envoy-Origin-Project, Envoy-Mailbox-Stream-Id, Envoy-Source-Stream-Id, Envoy-Source-Seq and
// Envoy-Session-Contexts, which names the mailbox's own context among the session's. It computes
// the digest from the stated sender, the publication id and the source subject, and takes nothing
// from the source's headers, a source-supplied Envoy-Publication-Digest included, so the block
// keeps FanoutCopyHeaderMaxBytes(ContextCap) whatever the source held.
func BuildFanoutCopyHeader(in FanoutCopy) (Headers, error) {
	if err := checkCopyCommon(in.SourceSubject, in.OriginProject, in.MailboxStreamID); err != nil {
		return nil, err
	}
	_, ctx, isSession := parseSessionMailbox(in.MailboxSubject)
	switch {
	case !isSession:
		return nil, errors.New("native: a fan-out copy goes to a session mailbox")
	case !ValidStreamID(in.SourceStreamID):
		return nil, errors.New("native: the source stream id is no stream id")
	case in.SourceSeq < 1:
		return nil, errors.New("native: a source is stored at a sequence above 0")
	case in.Nonce != "" && !isRandomID(in.Nonce):
		return nil, errors.New("native: a retry nonce is 32 lowercase hex characters")
	}
	contexts, err := SessionContextsHeaderValue(in.SessionContexts, in.ContextCap)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(in.SessionContexts, ctx) {
		return nil, errors.New("native: the session's contexts do not name the mailbox's own")
	}
	digest, err := ComputePublicationDigest(in.Sender, in.PublicationID, in.SourceSubject)
	if err != nil {
		return nil, err
	}
	id, err := CopyID(digest, in.MailboxSubject)
	if err != nil {
		return nil, err
	}
	headers := appendFanoutWriterHeaders(make(Headers, 0, 11), FanoutCopyTTL, id, in.Nonce, in.FencePartition, in.FenceSeq)
	return append(headers,
		HeaderField{HeaderPublicationDigest, digest.String()},
		HeaderField{HeaderOriginSubject, in.SourceSubject},
		HeaderField{HeaderOriginProject, in.OriginProject},
		HeaderField{HeaderMailboxStreamID, in.MailboxStreamID},
		HeaderField{HeaderSourceStreamID, in.SourceStreamID},
		HeaderField{HeaderSourceSeq, FormatSequence(in.SourceSeq)},
		HeaderField{HeaderSessionContexts, contexts},
	), nil
}

// FanoutMarker is a marker fan-out writes into a session mailbox, and the inputs its id derives
// from. Each kind reads its own inputs and refuses those of another kind; an empty text or a 0
// sequence names no input.
type FanoutMarker struct {
	// Kind is MarkerRegistration, MarkerRebuildComplete, MarkerTerm, the content-free marker of an
	// owner term's first write to the mailbox, MarkerRefusal, or a session gap kind
	// (GapKindRetention, GapKindStreamReplaced, GapKindRepositoryWithheld, GapKindContextUnknown),
	// which a gap marker carries in Envoy-Gap-Kind under Envoy-Marker MarkerGap.
	Kind            string
	MailboxSubject  string
	MailboxStreamID string
	// SourceStreamID and SourceSeq are a registration marker's resolved pair, the pair
	// ResolveRegistration returns for its registration: a position in ENVOY_NOTIFICATIONS, which
	// the marker carries in Envoy-Source-Stream-Id and Envoy-Source-Seq (MarkerSource).
	SourceStreamID string
	SourceSeq      uint64
	// RegistrationOrigin and RegistrationRevision are a registration marker's registration
	// identity, its origin and the positive revision it names (never null and never 0), and
	// NotificationsStreamID the identity of ENVOY_NOTIFICATIONS under which fan-out resolved the
	// pair it carries. Its id derives from these and the pair (FanoutMarkerID).
	RegistrationOrigin    string
	RegistrationRevision  uint64
	NotificationsStreamID string
	// RecoveryID is a rebuild_complete marker's recovery: the recovery id of the restore whose
	// boundary the partition's rebuild passed.
	RecoveryID string
	// GapStreamID and GapFirstSeq are a gap marker's stream identity and the first sequence the
	// gap covers, for each session gap kind but GapKindContextUnknown.
	GapStreamID string
	GapFirstSeq uint64
	// GapContext and GapLoss are a context_unknown marker's context id and loss identity, which it
	// carries in Envoy-Gap-Context and Envoy-Gap-Loss.
	GapContext string
	GapLoss    string
	// RefusalCount and RefusalFirstMs are a refusal marker's count of refused copies and the time of
	// the first of them, in milliseconds since the Unix epoch, which its id derives from;
	// RefusalLastMs and RefusalLimit are the time of the latest of them and the limit it hit. It
	// carries the four in Envoy-Refusal-Count, Envoy-Refusal-First, Envoy-Refusal-Last and
	// Envoy-Refusal-Limit; a time of 0 is the epoch.
	RefusalCount   uint64
	RefusalFirstMs int64
	RefusalLastMs  int64
	RefusalLimit   string
	// FencePartition is the partition whose mailbox fence the publish checks, at FenceSeq, for
	// every kind but MarkerTerm, which names neither.
	FencePartition uint64
	FenceSeq       uint64
	// ExpectedSeq is a term marker's condition: the last sequence of its own mailbox subject that
	// its writer read, which the publish expects there, 0 for a subject that holds none.
	ExpectedSeq uint64
	// Nonce is the retry nonce fan-out recorded before a re-store under the marker's id, or, on a
	// term marker, the fresh nonce of each publish: 32 lowercase hex characters, or "" for none.
	Nonce string
}

// checkFanoutMarker refuses m unless it is a marker of a fan-out kind into a session mailbox,
// holding each input its kind reads and none of another kind's.
func checkFanoutMarker(m FanoutMarker) error {
	if _, _, isSession := parseSessionMailbox(m.MailboxSubject); !isSession {
		return errors.New("native: a fan-out marker goes to a session mailbox")
	}
	registration := m.SourceStreamID != "" || m.SourceSeq != 0 || m.RegistrationOrigin != "" || m.RegistrationRevision != 0 || m.NotificationsStreamID != ""
	rebuild := m.RecoveryID != ""
	gap := m.GapStreamID != "" || m.GapFirstSeq != 0
	loss := m.GapContext != "" || m.GapLoss != ""
	refusal := m.RefusalCount != 0 || m.RefusalFirstMs != 0 || m.RefusalLastMs != 0 || m.RefusalLimit != ""
	if m.Kind == MarkerTerm {
		if registration || rebuild || gap || loss || m.FencePartition != 0 || m.FenceSeq != 0 {
			return errors.New("native: a term marker names no registration record, recovery, gap, loss or fence: its one condition is its own mailbox subject's last sequence")
		}
		return nil
	}
	if m.ExpectedSeq != 0 {
		return errors.New("native: only a term marker names an expected sequence of its own mailbox subject")
	}
	switch {
	case m.Kind == MarkerRegistration:
		if !ValidStreamID(m.SourceStreamID) || m.SourceSeq < 1 || !ValidStreamID(m.RegistrationOrigin) || m.RegistrationRevision < 1 || m.RegistrationRevision > JSONSequenceMax || !ValidStreamID(m.NotificationsStreamID) || rebuild || gap || loss || refusal {
			return errors.New("native: a registration marker names its registration's resolved pair, a stream identity and a sequence above 0, its registration's origin and a revision from 1 to JSONSequenceMax, and the ENVOY_NOTIFICATIONS identity it was resolved under, and no recovery, gap, loss or refusal")
		}
	case m.Kind == MarkerRebuildComplete:
		// A recovery id is one word of characters that print, with no white space.
		printable := utf8.ValidString(m.RecoveryID) && !strings.ContainsFunc(m.RecoveryID, func(r rune) bool {
			return unicode.IsSpace(r) || !unicode.IsGraphic(r)
		})
		if m.RecoveryID == "" || !printable || registration || gap || loss || refusal {
			return errors.New("native: a rebuild_complete marker names its recovery id, and no registration record, gap, loss or refusal")
		}
	case m.Kind == MarkerRefusal:
		if m.RefusalCount < 1 || m.RefusalFirstMs < 0 || m.RefusalLastMs < m.RefusalFirstMs || m.RefusalLastMs > RefusalTimeMaxMs || !slices.Contains(refusalLimits, m.RefusalLimit) || registration || rebuild || gap || loss {
			return errors.New("native: a refusal marker names a count from 1 to the largest sequence, the times of its first and its latest refusal from 0 to RefusalTimeMaxMs, the latest no earlier than the first, and a limit of refusalLimits, and no registration record, recovery, gap or loss")
		}
	case m.Kind == GapKindContextUnknown:
		if !ValidGapContextHeader(m.GapContext) || !ValidGapLossHeader(m.GapLoss) || registration || rebuild || gap || refusal {
			return errors.New("native: a context_unknown marker names its context id and its loss identity, each 64 lowercase hex characters, and no registration record, recovery, gap position or refusal")
		}
	case slices.Contains(sessionGapKinds, m.Kind):
		if !ValidStreamID(m.GapStreamID) || m.GapFirstSeq < 1 || registration || rebuild || loss || refusal {
			return errors.New("native: a gap marker names its stream identity and a first sequence above 0, and no registration record, recovery, loss or refusal")
		}
	default:
		return fmt.Errorf("native: %q is no kind of fan-out marker", m.Kind)
	}
	return nil
}

// FanoutMarkerID is the id of m, in lowercase hex. A registration marker's is SHA-256 over
// RegistrationMarkerIDTag, its registration identity's origin and revision, the pair it carries
// (SourceStreamID and SourceSeq), the identity of ENVOY_NOTIFICATIONS under which fan-out resolved
// that pair and its mailbox subject. Every other marker's is SHA-256 over FanoutMarkerIDTag, the
// marker's kind, the inputs of its kind and its mailbox subject: a rebuild_complete marker's
// recovery id, a refusal marker's count and first time, each as a sequence, a context_unknown
// marker's loss identity, as its 32 bytes in one length-prefixed field, as CopyID takes a
// publication digest, any other gap marker's stream identity and first sequence, and none for a
// term marker. Each is framed as every native digest is. So a retried registration, rebuild,
// refusal marker or gap writes the same id into the same mailbox, and the duplicate window stores
// it once, while each mailbox's marker has an id of its own, a change of a registration's pair, a
// refusal marker that counts more refusals or a later loss of one context another; each publish of
// a term marker takes a nonce of its own. A refusal marker's frame carries each input of its id,
// republished or in a catch-up frame, so a library computes the id from the frame. Fan-out stores
// the marker under Nats-Msg-Id FanoutMsgIDPrefix and this id.
func FanoutMarkerID(m FanoutMarker) (string, error) {
	if err := checkFanoutMarker(m); err != nil {
		return "", err
	}
	if m.Kind == MarkerRegistration {
		w := newDigestWriter(RegistrationMarkerIDTag)
		w.text(m.RegistrationOrigin)
		w.seq(m.RegistrationRevision)
		w.text(m.SourceStreamID)
		w.seq(m.SourceSeq)
		w.text(m.NotificationsStreamID)
		w.text(m.MailboxSubject)
		return w.hexSum()
	}
	w := newDigestWriter(FanoutMarkerIDTag)
	w.text(m.Kind)
	switch m.Kind {
	case MarkerTerm:
	case MarkerRebuildComplete:
		w.text(m.RecoveryID)
	case MarkerRefusal:
		w.seq(m.RefusalCount)
		w.seq(uint64(m.RefusalFirstMs))
	case GapKindContextUnknown:
		loss, _ := hex.DecodeString(m.GapLoss)
		w.raw(loss)
	default:
		w.text(m.GapStreamID)
		w.seq(m.GapFirstSeq)
	}
	w.text(m.MailboxSubject)
	return w.hexSum()
}

// BuildFanoutMarkerHeader is the header block fan-out writes on a marker, in this order: the lines
// BuildFanoutCopyHeader opens a copy with (Nats-TTL FanoutCopyTTL, or RefusalMarkerTTL on a refusal
// marker, Nats-Msg-Id FanoutMsgIDPrefix and the marker's id, FanoutMarkerID, with ":" and the nonce
// on a re-store under a nonce, and the mailbox fence's Nats-Expected-Last-Subject-Sequence and
// Nats-Expected-Last-Subject-Sequence-Subject), then Envoy-Mailbox-Stream-Id, Envoy-Marker, and a
// registration marker's Envoy-Source-Stream-Id and Envoy-Source-Seq, a refusal marker's
// Envoy-Refusal-Count, Envoy-Refusal-First, Envoy-Refusal-Last and Envoy-Refusal-Limit, or a gap
// marker's Envoy-Gap-Kind, which a context_unknown marker follows with Envoy-Gap-Context and
// Envoy-Gap-Loss. A term marker carries its nonce on every publish, and its condition is its own
// mailbox subject's last sequence, ExpectedSeq, in place of the fence's. It carries no
// Envoy-Publication-Digest, origin, Envoy-Session-Contexts or Envoy-Mailbox-Predecessor line, so
// DecodeFrame takes it as the marker it is, republished or in a service frame, and its block keeps
// CopyHeaderMaxBytes of every context cap. It refuses a marker checkFanoutMarker refuses, a mailbox
// stream id that is no stream id, a nonce that is no random id and a term marker with no nonce
// before it writes a line.
func BuildFanoutMarkerHeader(m FanoutMarker) (Headers, error) {
	id, err := FanoutMarkerID(m)
	if err != nil {
		return nil, err
	}
	if !ValidStreamID(m.MailboxStreamID) {
		return nil, errors.New("native: the mailbox stream id is no stream id")
	}
	if m.Nonce != "" && !isRandomID(m.Nonce) {
		return nil, errors.New("native: a retry nonce is 32 lowercase hex characters")
	}
	if m.Kind == MarkerTerm && m.Nonce == "" {
		return nil, errors.New("native: each publish of a term marker carries a nonce of its own")
	}
	marker := m.Kind
	if slices.Contains(sessionGapKinds, m.Kind) {
		marker = MarkerGap
	}
	ttl := FanoutCopyTTL
	if m.Kind == MarkerRefusal {
		ttl = RefusalMarkerTTL
	}
	headers := appendFanoutWriterHeaders(make(Headers, 0, 10), ttl, id, m.Nonce, m.FencePartition, m.FenceSeq)
	if m.Kind == MarkerTerm {
		headers[2] = HeaderField{HeaderNatsExpectedLastSubjectSequence, FormatSequence(m.ExpectedSeq)}
		headers[3] = HeaderField{HeaderNatsExpectedLastSubjectSequenceSubject, m.MailboxSubject}
	}
	headers = append(headers,
		HeaderField{HeaderMailboxStreamID, m.MailboxStreamID},
		HeaderField{HeaderMarker, marker},
	)
	switch {
	case m.Kind == MarkerRegistration:
		headers = append(headers,
			HeaderField{HeaderSourceStreamID, m.SourceStreamID},
			HeaderField{HeaderSourceSeq, FormatSequence(m.SourceSeq)},
		)
	case m.Kind == MarkerRefusal:
		headers = append(headers,
			HeaderField{HeaderRefusalCount, FormatSequence(m.RefusalCount)},
			HeaderField{HeaderRefusalFirst, strconv.FormatInt(m.RefusalFirstMs, 10)},
			HeaderField{HeaderRefusalLast, strconv.FormatInt(m.RefusalLastMs, 10)},
			HeaderField{HeaderRefusalLimit, m.RefusalLimit},
		)
	case marker == MarkerGap:
		headers = append(headers, HeaderField{HeaderGapKind, m.Kind})
		if m.Kind == GapKindContextUnknown {
			headers = append(headers, HeaderField{HeaderGapContext, m.GapContext}, HeaderField{HeaderGapLoss, m.GapLoss})
		}
	}
	return headers, nil
}

// BuildRoleCopyHeader is the header block the role service writes on a role copy, in this order:
// Nats-TTL RoleCopyTTL, Nats-Msg-Id RoleCopyMsgIDPrefix and the publication digest,
// Nats-Expected-Last-Subject-Sequence (the predecessor), Envoy-Publication-Digest,
// Envoy-Origin-Subject, Envoy-Origin-Project, Envoy-Mailbox-Stream-Id and Envoy-Role-Predecessor.
// The expectation makes the store land only directly after its predecessor, so concurrent stores
// by two replicas keep stored order.
func BuildRoleCopyHeader(in RoleCopy) (Headers, error) {
	if err := checkCopyCommon(in.OriginSubject, in.OriginProject, in.MailboxStreamID); err != nil {
		return nil, err
	}
	if mailboxKindOf(in.MailboxSubject) != MailboxKindRole {
		return nil, errors.New("native: a role copy goes to a role mailbox")
	}
	digest, err := ComputePublicationDigest(in.Sender, in.PublicationID, in.OriginSubject)
	if err != nil {
		return nil, err
	}
	digestHex := digest.String()
	predecessor := FormatSequence(in.Predecessor)
	return Headers{
		{HeaderNatsTTL, RoleCopyTTL},
		{HeaderNatsMsgID, RoleCopyMsgIDPrefix + digestHex},
		{HeaderNatsExpectedLastSubjectSequence, predecessor},
		{HeaderPublicationDigest, digestHex},
		{HeaderOriginSubject, in.OriginSubject},
		{HeaderOriginProject, in.OriginProject},
		{HeaderMailboxStreamID, in.MailboxStreamID},
		{HeaderRolePredecessor, predecessor},
	}, nil
}
