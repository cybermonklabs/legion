package rolelease

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrNoReader refuses a message whose sender could not be told how it ends.
var ErrNoReader = errors.New("rolelease: the sender reads no notices")

// Sender is who sent a message.
type Sender struct {
	Kind      CallerKind
	Principal string
	// Session is the verified session of a CallerSession, or the one that another caller states. It is
	// empty for none.
	Session string
}

func (s Sender) nobody() bool { return s.Kind == CallerOperator && s.Session == "" }

// Mentions are the projects that a message names, by the listener's rule for a frame. NewCopy adds the
// role's own.
type Mentions struct {
	Projects []string
	// Placed is false for a message that this rule cannot place in any project.
	Placed bool
}

// Message is what a send brings about its message.
type Message struct {
	To   Role
	From Sender
	// ID is the message id that the caller gave. A retry has the same one.
	ID string
	// Origin is the subject on which the message was sent.
	Origin string
	Mentions
	// NoticeID and NoticeEventID are random ids of 32 lowercase hexadecimal characters.
	NoticeID      string
	NoticeEventID string
	// DaemonLane is the subject where a CallerDaemon reads its notices.
	DaemonLane string
}

// CopyRecord is what the mailbox keeps of a message beside its text. Every later decision about the
// message rests on it and never on the text.
type CopyRecord struct {
	Origin string
	// Digest is the publication digest of a page.
	Digest string
	Mentions
	From Sender
	// NoticeTo is the subject where the sender reads notices, empty for an operator that named no session:
	// there is nobody to tell.
	NoticeTo string
	// NoticeID and NoticeEventID are the ids of the notice of its end. They are fixed before there is a
	// notice, so a notice that is sent twice is dropped once.
	NoticeID      string
	NoticeEventID string
}

const (
	sessionNotices  = "notifications.envoy.notice."
	dispatchNotices = "notifications.envoy.kept.expired."
)

// NewCopy is the record of m. It refuses a message without an id, since two of them would be one, and
// with ErrNoReader one whose sender could not be told of its end.
func NewCopy(m Message) (CopyRecord, error) {
	if m.ID == "" {
		return CopyRecord{}, errors.New("rolelease: the message has no id")
	}
	digest, err := native.ComputePublicationDigest(m.From.Session, native.MsgIDPublicationID(m.ID), m.Origin)
	if err != nil {
		return CopyRecord{}, err
	}
	c := CopyRecord{
		Origin: m.Origin, Digest: digest.String(), From: m.From, NoticeID: m.NoticeID, NoticeEventID: m.NoticeEventID,
		Mentions: Mentions{Placed: m.Placed, Projects: slices.DeleteFunc(
			distinct(append(slices.Clone(m.Projects), m.To.Project)), func(project string) bool { return project == contracts.NoProject })},
	}
	switch {
	case m.From.Kind == CallerDispatch:
		c.NoticeTo = dispatchNotices + m.To.Key()
	case m.From.Kind == CallerDaemon:
		c.NoticeTo = m.DaemonLane
	case m.From.Session != "":
		c.NoticeTo = sessionNotices + m.To.Project + "." + m.From.Session
	}
	return c, c.check()
}

// CopyID names the message with this id of this sender to this role: in the mailbox, and as the key of
// its outcome. Every text goes in with its length, so no two senders share a name.
func CopyID(from Sender, messageID string, to Role) string {
	return digestOf(sha256.New(), "envoy-role-copy-v1", string(from.Kind), from.Principal, from.Session, messageID, to.Mailbox())
}

func digestOf(h hash.Hash, texts ...string) string {
	for _, text := range texts {
		h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(text))))
		io.WriteString(h, text)
	}
	return hex.EncodeToString(h.Sum(nil))
}

type copyWire struct {
	V             int        `json:"v"`
	Origin        string     `json:"origin"`
	Digest        string     `json:"digest"`
	Projects      []string   `json:"projects"`
	Placed        bool       `json:"placed"`
	Kind          CallerKind `json:"sender_kind"`
	Principal     *string    `json:"sender_principal"`
	Session       *string    `json:"sender_session"`
	NoticeTo      *string    `json:"notice_to"`
	NoticeID      string     `json:"notice_id"`
	NoticeEventID string     `json:"notice_event_id"`
}

var randomID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func checkSubject(subject string) error {
	for token := range strings.SplitSeq(subject, ".") {
		if !native.ValidSubjectToken(token) || len(subject) > native.SubjectMaxBytes {
			return fmt.Errorf("%q is no subject", subject)
		}
	}
	return nil
}

func (c CopyRecord) check() error {
	if c.NoticeTo == "" && !c.From.nobody() {
		return fmt.Errorf("%w: it is a %s", ErrNoReader, c.From.Kind)
	}
	switch c.From.Kind {
	case CallerSession, CallerDispatch, CallerDaemon, CallerOperator:
	default:
		return fmt.Errorf("%q is no kind of sender", c.From.Kind)
	}
	if c.From.Principal == "" && c.From.Kind != CallerSession {
		return errors.New("the sender has no principal")
	}
	if _, err := native.ParsePublicationDigest(c.Digest); err != nil {
		return err
	}
	if !randomID.MatchString(c.NoticeID) || !randomID.MatchString(c.NoticeEventID) || c.NoticeID == c.NoticeEventID {
		return errors.New("the notice of its end has no two random ids")
	}
	if c.NoticeTo != "" {
		if err := checkSubject(c.NoticeTo); err != nil {
			return err
		}
	}
	return errors.Join(checkSubject(c.Origin), checkProjects(c.Projects))
}

// EncodeCopy is the stored text of c, one line that fits into a header.
func EncodeCopy(c CopyRecord) ([]byte, error) {
	return encodeRecord("the record of a copy", c.check(), copyWire{
		V: recordVersion, Origin: c.Origin, Digest: c.Digest, Projects: c.Projects, Placed: c.Placed,
		Kind: c.From.Kind, Principal: orNull(c.From.Principal), Session: orNull(c.From.Session),
		NoticeTo: orNull(c.NoticeTo), NoticeID: c.NoticeID, NoticeEventID: c.NoticeEventID,
	})
}

// DecodeCopy reads the record of a copy.
func DecodeCopy(raw []byte) (CopyRecord, error) {
	return decodeRecord("the record of a copy", raw, func(wire copyWire) CopyRecord {
		return CopyRecord{
			Origin: wire.Origin, Digest: wire.Digest, Mentions: Mentions{wire.Projects, wire.Placed},
			From:     Sender{Kind: wire.Kind, Principal: orZero(wire.Principal), Session: orZero(wire.Session)},
			NoticeTo: orZero(wire.NoticeTo), NoticeID: wire.NoticeID, NoticeEventID: wire.NoticeEventID,
		}
	}, EncodeCopy)
}
