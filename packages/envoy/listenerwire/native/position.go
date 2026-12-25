package native

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

type LegacyPosition struct {
	SourceStreamID string
	SourceSeq      uint64
}

type NativePosition struct {
	MailboxStreamID    string
	MailboxSubject     string
	MailboxSeq         uint64
	RegistrationSeq    uint64
	RegistrationStream string
	ReadSeq            uint64
	SourceStreamID     string
	SourceSeq          uint64
	AccountedSeq       uint64
	AccountedAt        time.Time
	Outcome            PositionOutcome
	Repeats            uint64
	// Activated says that the context takes live messages under this record's registration pair and
	// mailbox stream. A write that names another of either, or that starts ReadSeq again at 0,
	// leaves it out.
	Activated bool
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
	Activated          bool            `json:"activated,omitempty"`
}

func LegacyPositionKey(sid string) (string, error) {
	if !ValidLegacySessionID(sid) {
		return "", fmt.Errorf("native: %q is not a session id of the legacy path", sid)
	}
	return sid + "." + LegacyPositionToken, nil
}

func NativePositionKey(sid, ctx string) (string, error) {
	if err := checkContext(sid, ctx); err != nil {
		return "", err
	}
	pkey, err := TextDigest(PositionKeyTag, sid, ctx)
	if err != nil {
		return "", err
	}
	return NativePositionKeyToken + "." + pkey, nil
}

func PredecessorProgressKey(sid, ctx, predecessor string) (string, error) {
	if err := checkContext(sid, ctx); err != nil {
		return "", err
	}
	if err := checkNativeSessionID(predecessor); err != nil {
		return "", err
	}
	pred, err := TextDigest(PredecessorProgressKeyTag, sid, ctx, predecessor)
	if err != nil {
		return "", err
	}
	return PredecessorProgressKeyToken + "." + pred, nil
}

func checkContext(sid, ctx string) error {
	_, err := underContext("", sid, ctx)
	return err
}

func RegistrationStream(identity string) (string, error) {
	if !ValidStreamID(identity) {
		return "", fmt.Errorf("native: %q is not a stream identity", identity)
	}
	return plainDigest(identity), nil
}

func (p NativePosition) Key() (string, error) {
	sid, ctx, ok := parseSessionMailbox(p.MailboxSubject)
	if !ok {
		return "", fmt.Errorf("native: %q is not a session context's mailbox", p.MailboxSubject)
	}
	return NativePositionKey(sid, ctx)
}

func (p NativePosition) KeySubject() (string, error) {
	key, err := p.Key()
	return keySubject(PositionsBucket, key, err)
}

func parseSessionMailbox(subject string) (sid, ctx string, ok bool) {
	rest, found := strings.CutPrefix(subject, SessionMailboxPrefix)
	if !found {
		return "", "", false
	}
	sid, ctx, found = strings.Cut(rest, ".")
	return sid, ctx, found && ValidNativeSessionID(sid) && ValidContextID(ctx)
}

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
		Activated:          p.Activated,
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

func DecodeNativePosition(raw []byte) (NativePosition, error) {
	r := readRecord("native position", raw, 0)
	r.keys([]string{"protocol", "mailbox_stream_id", "mailbox_subject", "mailbox_seq", "registration_seq", "registration_stream", "read_seq", "source_stream_id", "source_seq", "accounted_seq", "outcome", "repeats"}, "accounted_at", "activated")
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
	if r.has("activated") {
		if p.Activated = r.boolean("activated"); !p.Activated {
			r.fail("activated is not true")
		}
		if p.ReadSeq == 0 {
			r.fail("activated is true with a read_seq of 0")
		}
		if p.RegistrationSeq == 0 {
			r.fail("activated is true with a registration_seq of 0")
		}
	}
	if err := r.failed(); err != nil {
		return NativePosition{}, err
	}
	return p, nil
}
