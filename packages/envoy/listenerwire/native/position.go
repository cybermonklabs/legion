package native

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native/subjectspec"
)

// A session's positions in the envoy_session_positions bucket: the legacy path's under
// <sid>.legacy and each native context's under n.<pkey>, the twins of packages/contracts'
// decodeEnvoyLegacyPosition, decodeEnvoyNativePosition and encodeEnvoyNativePosition, which
// fixtures/envoy-native/position.json holds both languages to, and the predecessor-progress key
// p.<pred> of the same bucket. No role receipt and no client resume hint is an input to either
// record's writer.

// LegacyPosition is a session's legacy position: the source stream's identity and the session's
// source position on it, which only the listener's durable acknowledgements advance.
type LegacyPosition struct {
	SourceStreamID string
	SourceSeq      uint64
}

// NativePosition is a native context's position, each field as the parent design's "Context
// admission and eligibility" gives it.
type NativePosition struct {
	// MailboxStreamID is the identity of the mailbox stream every value below is bound to.
	MailboxStreamID string
	// MailboxSubject is the context's own mailbox (SessionMailboxSubject).
	MailboxSubject string
	// MailboxSeq is the stream sequence of the last copy the context handled from its own subject.
	MailboxSeq uint64
	// RegistrationSeq and RegistrationStream are the registration in force by the pair
	// ResolveRegistration returns for it: RegistrationSeq a sequence of ENVOY_NOTIFICATIONS, and
	// RegistrationStream the SHA-256 of the identity of ENVOY_NOTIFICATIONS that sequence is of, as
	// 64 lowercase hexadecimal characters. ReadSeq is valid only for that resolved pair.
	RegistrationSeq    uint64
	RegistrationStream string
	// ReadSeq is the context's merged-view cursor.
	ReadSeq uint64
	// SourceStreamID and SourceSeq are the highest source the context handled: "" and 0 together
	// before it handles its first copy, and neither alone.
	SourceStreamID string
	SourceSeq      uint64
	// AccountedSeq and AccountedAt are the retention watermark: AccountedAt is a catch-up service
	// time, never a host clock, and zero until the first watermark, which AccountedSeq 0 then reads
	// as expired.
	AccountedSeq uint64
	AccountedAt  time.Time
	// Outcome is why the last write advanced the position, and Repeats how many frames the
	// position filter dropped or the receiver answered already-applied.
	Outcome PositionOutcome
	Repeats uint64
}

type legacyPositionWire struct {
	Protocol       int    `json:"protocol"`
	SourceStreamID string `json:"source_stream_id"`
	SourceSeq      uint64 `json:"source_seq"`
}

type nativePositionWire struct {
	Protocol           int             `json:"protocol"`
	MailboxStreamID    string          `json:"mailbox_stream_id"`
	MailboxSubject     string          `json:"mailbox_subject"`
	MailboxSeq         uint64          `json:"mailbox_seq"`
	RegistrationSeq    uint64          `json:"registration_seq"`
	RegistrationStream string          `json:"registration_stream"`
	ReadSeq            uint64          `json:"read_seq"`
	SourceStreamID     string          `json:"source_stream_id"`
	SourceSeq          uint64          `json:"source_seq"`
	AccountedSeq       uint64          `json:"accounted_seq"`
	AccountedAt        string          `json:"accounted_at,omitempty"`
	Outcome            PositionOutcome `json:"outcome"`
	Repeats            uint64          `json:"repeats"`
}

// LegacyPositionKey is the key of a session's legacy position, <sid>.legacy, of a session id of
// the legacy path (ValidLegacySessionID).
func LegacyPositionKey(sid string) (string, error) {
	if !ValidLegacySessionID(sid) {
		return "", fmt.Errorf("native: %q is not a session id of the legacy path", sid)
	}
	return sid + "." + LegacyPositionToken, nil
}

// NativePositionKey is the key of a native context's position, n.<pkey>, where <pkey> is
// textDigest of PositionKeyTag over the session id and the context id: 66 bytes, whatever the
// session id's length. A reader computes it from the session and context it reads for.
func NativePositionKey(sid, ctx string) (string, error) {
	if err := checkContext(sid, ctx); err != nil {
		return "", err
	}
	pkey, err := textDigest(PositionKeyTag, sid, ctx)
	if err != nil {
		return "", err
	}
	return NativePositionKeyToken + "." + pkey, nil
}

// PredecessorProgressKey is the key of a successor's progress through one predecessor's context
// mailboxes, p.<pred>, where <pred> is textDigest of PredecessorProgressKeyTag over the successor's
// session id sid, its context id ctx and the predecessor's session id predecessor, in that order:
// 66 bytes, whatever the two session ids' lengths. A reader computes it from the successor's
// session and context and the predecessor.
func PredecessorProgressKey(sid, ctx, predecessor string) (string, error) {
	if err := checkContext(sid, ctx); err != nil {
		return "", err
	}
	if err := checkNativeSessionID(predecessor); err != nil {
		return "", err
	}
	pred, err := textDigest(PredecessorProgressKeyTag, sid, ctx, predecessor)
	if err != nil {
		return "", err
	}
	return PredecessorProgressKeyToken + "." + pred, nil
}

// checkContext refuses sid and ctx unless they are a session id of the native path and a context
// id.
func checkContext(sid, ctx string) error {
	_, err := underContext("", sid, ctx)
	return err
}

// RegistrationStream is the registration_stream a native position names for identity, the
// identity of ENVOY_NOTIFICATIONS of the registration in force's resolved pair, the pair
// ResolveRegistration returns for it: the SHA-256 of the identity's bytes as 64 lowercase
// hexadecimal characters, with no domain tag and no length prefix (plainDigest), so catch-up and
// both native libraries name one stream by one digest. An identity that ValidStreamID refuses is
// refused. The TypeScript twin is registrationStream in packages/contracts'
// src/envoy-native-records.ts.
func RegistrationStream(identity string) (string, error) {
	if !ValidStreamID(identity) {
		return "", fmt.Errorf("native: %q is not a stream identity", identity)
	}
	return plainDigest(identity), nil
}

// Key is p's key, read from its mailbox subject.
func (p NativePosition) Key() (string, error) {
	sid, ctx, ok := parseSessionMailbox(p.MailboxSubject)
	if !ok {
		return "", fmt.Errorf("native: %q is not a session context's mailbox", p.MailboxSubject)
	}
	return NativePositionKey(sid, ctx)
}

// KeySubject is the subject of p's key (NativePositionKeySubject), read from its mailbox subject.
func (p NativePosition) KeySubject() (string, error) {
	key, err := p.Key()
	return keySubject(subjectspec.PositionsBucket, key, err)
}

// parseSessionMailbox reads the session and context a session context's mailbox subject names.
func parseSessionMailbox(subject string) (sid, ctx string, ok bool) {
	rest, found := strings.CutPrefix(subject, subjectspec.SessionMailboxPrefix)
	if !found {
		return "", "", false
	}
	sid, ctx, found = strings.Cut(rest, ".")
	return sid, ctx, found && ValidNativeSessionID(sid) && ValidContextID(ctx)
}

// EncodeLegacyPosition writes p as the bucket stores it, refusing what DecodeLegacyPosition refuses.
func EncodeLegacyPosition(p LegacyPosition) ([]byte, error) {
	raw, err := encodeRecord(legacyPositionWire{Protocol: PositionProtocol, SourceStreamID: p.SourceStreamID, SourceSeq: p.SourceSeq}, p.SourceStreamID)
	if err != nil {
		return nil, err
	}
	if _, err := DecodeLegacyPosition(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeLegacyPosition reads a legacy position the bucket stores.
func DecodeLegacyPosition(raw []byte) (LegacyPosition, error) {
	r := readRecord("legacy position", raw, 0)
	r.keys([]string{"protocol", "source_stream_id", "source_seq"})
	r.protocol(PositionProtocol)
	p := LegacyPosition{
		SourceStreamID: r.streamIdentity("source_stream_id"),
		SourceSeq:      r.integer("source_seq", JSONSequenceMax),
	}
	if err := r.failed(); err != nil {
		return LegacyPosition{}, err
	}
	return p, nil
}

// EncodeNativePosition writes p as the bucket stores it, refusing what DecodeNativePosition refuses.
func EncodeNativePosition(p NativePosition) ([]byte, error) {
	wire := nativePositionWire{
		Protocol:           PositionProtocol,
		MailboxStreamID:    p.MailboxStreamID,
		MailboxSubject:     p.MailboxSubject,
		MailboxSeq:         p.MailboxSeq,
		RegistrationSeq:    p.RegistrationSeq,
		RegistrationStream: p.RegistrationStream,
		ReadSeq:            p.ReadSeq,
		SourceStreamID:     p.SourceStreamID,
		SourceSeq:          p.SourceSeq,
		AccountedSeq:       p.AccountedSeq,
		Outcome:            p.Outcome,
		Repeats:            p.Repeats,
	}
	if !p.AccountedAt.IsZero() {
		wire.AccountedAt = canonicalTime(p.AccountedAt)
	}
	raw, err := encodeRecord(wire, p.MailboxStreamID, p.MailboxSubject, p.RegistrationStream, p.SourceStreamID, string(p.Outcome))
	if err != nil {
		return nil, err
	}
	if _, err := DecodeNativePosition(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// DecodeNativePosition reads a native context's position the bucket stores. It refuses an
// unknown protocol version or outcome, a missing or unknown field, a mailbox subject that is no
// session context's, a registration_stream that is not 64 lowercase hexadecimal characters, a
// sequence past JSONSequenceMax, a time that is not canonical, an accounted_seq above 0 with no
// accounted_at, and a source of which one half names no source and the other does: an empty
// source_stream_id with a source_seq above 0, or a stream identity with source_seq 0.
func DecodeNativePosition(raw []byte) (NativePosition, error) {
	r := readRecord("native position", raw, 0)
	r.keys([]string{"protocol", "mailbox_stream_id", "mailbox_subject", "mailbox_seq", "registration_seq", "registration_stream", "read_seq", "source_stream_id", "source_seq", "accounted_seq", "outcome", "repeats"}, "accounted_at")
	r.protocol(PositionProtocol)
	p := NativePosition{
		MailboxStreamID:    r.streamIdentity("mailbox_stream_id"),
		MailboxSeq:         r.integer("mailbox_seq", JSONSequenceMax),
		RegistrationSeq:    r.integer("registration_seq", JSONSequenceMax),
		RegistrationStream: r.matching("registration_stream", isDigestHex, "a SHA-256 digest of 64 lowercase hexadecimal characters"),
		ReadSeq:            r.integer("read_seq", JSONSequenceMax),
		SourceStreamID: r.matching("source_stream_id", func(value string) bool {
			return value == "" || ValidStreamID(value)
		}, "a stream identity or empty"),
		SourceSeq:    r.integer("source_seq", JSONSequenceMax),
		AccountedSeq: r.integer("accounted_seq", JSONSequenceMax),
		Repeats:      r.integer("repeats", JSONSequenceMax),
	}
	// A context that has handled no copy yet names no source: an empty source_stream_id and
	// source_seq 0, which only come together.
	if (p.SourceStreamID == "") != (p.SourceSeq == 0) {
		r.fail("source_stream_id is empty exactly when source_seq is 0, for a context that has handled no copy yet")
	}
	if r.decode("mailbox_subject", &p.MailboxSubject, "a string") {
		if _, _, ok := parseSessionMailbox(p.MailboxSubject); !ok {
			r.fail("mailbox_subject is not a session context's mailbox")
		}
	}
	if r.decode("outcome", &p.Outcome, "a string") && !slices.Contains(positionOutcomes, p.Outcome) {
		r.fail("outcome %q is none of %v", p.Outcome, positionOutcomes)
	}
	if r.has("accounted_at") {
		p.AccountedAt = r.time("accounted_at")
	}
	if p.AccountedSeq > 0 && p.AccountedAt.IsZero() {
		r.fail("accounted_seq is above 0 with no accounted_at")
	}
	if err := r.failed(); err != nil {
		return NativePosition{}, err
	}
	return p, nil
}
