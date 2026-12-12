package native

import (
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FanoutMarkerIDTag is the domain tag of a fan-out marker's id (FanoutMarkerID).
const FanoutMarkerIDTag = "envoy-fanout-marker-id-v1"

// FanoutMarker is a marker fan-out writes into a session mailbox, and the inputs its id derives
// from. Each kind reads its own inputs and refuses those of another kind.
type FanoutMarker struct {
	// Kind is MarkerRegistration, MarkerRebuildComplete, or a session gap kind (GapKindRetention,
	// GapKindStreamReplaced, GapKindRepositoryWithheld), which a gap marker carries in
	// Envoy-Gap-Kind under Envoy-Marker MarkerGap.
	Kind            string
	MailboxSubject  string
	MailboxStreamID string
	// SourceStreamID and SourceSeq are a registration marker's registration record: its position
	// in ENVOY_NOTIFICATIONS, which the marker carries in Envoy-Source-Stream-Id and
	// Envoy-Source-Seq (MarkerSource).
	SourceStreamID string
	SourceSeq      uint64
	// RecoveryID is a rebuild_complete marker's recovery: the recovery id of the restore whose
	// boundary the partition's rebuild passed.
	RecoveryID string
	// GapStreamID and GapFirstSeq are a gap marker's stream identity and the first sequence the
	// gap covers.
	GapStreamID string
	GapFirstSeq uint64
	// FencePartition is the partition whose mailbox fence the publish checks, at FenceSeq.
	FencePartition uint64
	FenceSeq       uint64
	// Nonce is the retry nonce fan-out recorded before a re-store under the marker's id: 32
	// lowercase hex characters, or "" for none.
	Nonce string
}

// checkFanoutMarker refuses m unless it is a marker of a fan-out kind into a session mailbox,
// holding each input its kind reads and none of another kind's.
func checkFanoutMarker(m FanoutMarker) error {
	if _, _, isSession := parseSessionMailbox(m.MailboxSubject); !isSession {
		return errors.New("native: a fan-out marker goes to a session mailbox")
	}
	registration := m.SourceStreamID != "" || m.SourceSeq != 0
	rebuild := m.RecoveryID != ""
	gap := m.GapStreamID != "" || m.GapFirstSeq != 0
	switch {
	case m.Kind == MarkerRegistration:
		if !ValidStreamID(m.SourceStreamID) || m.SourceSeq < 1 || rebuild || gap {
			return errors.New("native: a registration marker names its registration record's stream identity and a sequence above 0, and no recovery or gap")
		}
	case m.Kind == MarkerRebuildComplete:
		// A recovery id is one word of characters that print, with no white space.
		printable := utf8.ValidString(m.RecoveryID) && !strings.ContainsFunc(m.RecoveryID, func(r rune) bool {
			return unicode.IsSpace(r) || !unicode.IsGraphic(r)
		})
		if m.RecoveryID == "" || !printable || registration || gap {
			return errors.New("native: a rebuild_complete marker names its recovery id, and no registration record or gap")
		}
	case slices.Contains(sessionGapKinds, m.Kind):
		if !ValidStreamID(m.GapStreamID) || m.GapFirstSeq < 1 || registration || rebuild {
			return errors.New("native: a gap marker names its stream identity and a first sequence above 0, and no registration record or recovery")
		}
	default:
		return errors.New("native: " + m.Kind + " is no kind of fan-out marker")
	}
	return nil
}

// FanoutMarkerID is the id of m: SHA-256 over FanoutMarkerIDTag, the marker's kind, the inputs of
// its kind and its mailbox subject, in lowercase hex, framed as every native digest is. A
// registration marker's inputs are its registration record's stream identity and sequence, a
// rebuild_complete marker's its recovery id, and a gap marker's its stream identity and first
// sequence. So a retried registration, rebuild or gap writes the same id into the same mailbox, and
// the duplicate window stores it once, while each mailbox's marker has an id of its own. Fan-out
// stores the marker under Nats-Msg-Id FanoutMsgIDPrefix and this id.
func FanoutMarkerID(m FanoutMarker) (string, error) {
	if err := checkFanoutMarker(m); err != nil {
		return "", err
	}
	w := newDigestWriter(FanoutMarkerIDTag)
	w.text(m.Kind)
	switch m.Kind {
	case MarkerRegistration:
		w.text(m.SourceStreamID)
		w.seq(m.SourceSeq)
	case MarkerRebuildComplete:
		w.text(m.RecoveryID)
	default:
		w.text(m.GapStreamID)
		w.seq(m.GapFirstSeq)
	}
	w.text(m.MailboxSubject)
	return w.hexSum()
}

// BuildFanoutMarkerHeader is the header block fan-out writes on a marker, in this order: Nats-TTL
// FanoutCopyTTL, Nats-Msg-Id FanoutMsgIDPrefix and the marker's id (FanoutMarkerID, with ":" and
// the nonce on a re-store under a nonce), the mailbox fence's Nats-Expected-Last-Subject-Sequence
// and Nats-Expected-Last-Subject-Sequence-Subject, Envoy-Mailbox-Stream-Id, Envoy-Marker, then a
// registration marker's Envoy-Source-Stream-Id and Envoy-Source-Seq, or a gap marker's
// Envoy-Gap-Kind. It carries no Envoy-Publication-Digest, origin or Envoy-Session-Contexts line, so
// DecodeFrame takes it as the marker it is, republished or in a service frame, and its block keeps
// CopyHeaderMaxBytes of every context cap. Without its Nats-Msg-Id and fence lines, which a frame's
// reader does not decode, it is the stored marker of the frame contract's vectors.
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
	msgID := FanoutMsgIDPrefix + id
	if m.Nonce != "" {
		msgID += ":" + m.Nonce
	}
	marker := m.Kind
	if slices.Contains(sessionGapKinds, m.Kind) {
		marker = MarkerGap
	}
	headers := Headers{
		{HeaderNatsTTL, FanoutCopyTTL},
		{HeaderNatsMsgID, msgID},
		{HeaderNatsExpectedLastSubjectSequence, FormatSequence(m.FenceSeq)},
		{HeaderNatsExpectedLastSubjectSequenceSubject, MailboxFenceSubject(m.FencePartition)},
		{HeaderMailboxStreamID, m.MailboxStreamID},
		{HeaderMarker, marker},
	}
	switch {
	case m.Kind == MarkerRegistration:
		headers = append(headers,
			HeaderField{HeaderSourceStreamID, m.SourceStreamID},
			HeaderField{HeaderSourceSeq, FormatSequence(m.SourceSeq)},
		)
	case marker == MarkerGap:
		headers = append(headers, HeaderField{HeaderGapKind, m.Kind})
	}
	return headers, nil
}
