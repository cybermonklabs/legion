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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrNoReader refuses a message whose sender could not be told how it ends.
var ErrNoReader = errors.New("rolelease: the sender reads no notices")

// Sender is who sent a message.
type Sender struct {
	Kind      CallerKind
	Principal string
	Session   string
}

func (s Sender) nobody() bool {
	return s.Session == "" && (s.Kind == CallerOperator || s.Kind == CallerUnnamed)
}

// Mentions are the projects that a message names, by the listener's rule for a frame. NewCopy adds the role's
// own. Placed is false for a message that this rule cannot place in any project. Login is what the message asks
// of its reader's login. A stored record has it only where the message asks something, so a build that does not
// know it cannot read such a record (ErrUnreadable) and shows the copy to nobody. OnlyFor is a word for who can read
// the text at all. This release decides nothing by it, and a word that it does not know changes nothing.
type Mentions struct {
	Projects []string
	Placed   bool
	Login    native.LoginEntry
	OnlyFor  string
}

// Message is what a send brings about its message. If Public says that the project of To is public, the
// notice to a session lies under no project, since an edge listener holds back a notice under a project that
// the session's token does not name. Nobody asks Public about a message whose notice goes to no session.
type Message struct {
	To     Role
	Public Public
	From   Sender
	ID     string
	Origin string
	Mentions
	NoticeID      string
	NoticeEventID string
	DaemonLane    string
}

// CopyRecord is what the mailbox keeps of a message beside its text. Every later decision about the message
// rests on it and never on the text. The ids of the notice of its end are fixed before there is a notice, so
// a notice that is sent twice is dropped once. NoticeTo is empty if there is nobody to tell.
//
// Move says that a mover wrote the copy, and is the number of its move, 0 for the copy of a send. Only a mover sets
// it, and never by a word of the caller: a copy that names a move can be left out when its group goes back.
type CopyRecord struct {
	Origin string
	Digest string
	Mentions
	From          Sender
	NoticeTo      string
	NoticeID      string
	NoticeEventID string
	Move          uint64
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
		Mentions: Mentions{Placed: m.Placed, Login: m.Login, Projects: slices.DeleteFunc(
			distinct(append(slices.Clone(m.Projects), m.To.Project)), func(project string) bool { return project == contracts.NoProject })},
	}
	switch {
	case m.From.Kind == CallerDispatch:
		c.NoticeTo = dispatchNotices + m.To.Key()
	case m.From.Kind == CallerDaemon:
		c.NoticeTo = m.DaemonLane
	case m.From.Session != "":
		project := m.To.Project
		if sees(project, m.Public) == Yes {
			project = contracts.NoProject
		}
		c.NoticeTo = sessionNotices + project + "." + m.From.Session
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
	V             int               `json:"v"`
	Origin        string            `json:"origin"`
	Digest        string            `json:"digest"`
	Projects      []string          `json:"projects"`
	Placed        bool              `json:"placed"`
	Login         native.LoginEntry `json:"login,omitzero"`
	Kind          CallerKind        `json:"sender_kind"`
	Principal     *string           `json:"sender_principal"`
	Session       *string           `json:"sender_session"`
	NoticeTo      *string           `json:"notice_to"`
	NoticeID      string            `json:"notice_id"`
	NoticeEventID string            `json:"notice_event_id"`
	Move          uint64            `json:"move,omitzero"`
	OnlyFor       string            `json:"only_for,omitzero"`
}

var randomID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func checkSubject(subject string) error {
	if _, refused := native.RefusedSubjectPart(subject); refused || len(subject) > native.SubjectMaxBytes {
		return fmt.Errorf("%q is no subject", subject)
	}
	return nil
}

func (c CopyRecord) check() error {
	if err := checkNotice(c.From, c.NoticeTo, c.NoticeID, c.NoticeEventID); err != nil {
		return err
	}
	if _, err := native.ParsePublicationDigest(c.Digest); err != nil {
		return err
	}
	if c.Move > maxEpoch {
		return fmt.Errorf("move %d is too large", c.Move)
	}
	if !c.Login.Valid() {
		return errors.New("what it asks of the reader's login is in no known form")
	}
	return errors.Join(checkSubject(c.Origin), checkProjects(c.Projects))
}

func checkNotice(from Sender, to, noticeID, eventID string) error {
	if to == "" && !from.nobody() {
		return fmt.Errorf("%w: it is a %s", ErrNoReader, from.Kind)
	}
	switch from.Kind {
	case CallerSession, CallerDispatch, CallerDaemon, CallerOperator, CallerUnnamed:
	default:
		return fmt.Errorf("%q is no kind of sender", from.Kind)
	}
	if from.Principal == "" && from.Kind != CallerSession && from.Kind != CallerUnnamed {
		return errors.New("the sender has no principal")
	}
	if !randomID.MatchString(noticeID) || !randomID.MatchString(eventID) || noticeID == eventID {
		return errors.New("the notice of its end has no two random ids")
	}
	if to == "" {
		return nil
	}
	return checkSubject(to)
}

// EncodeCopy is the stored text of c, one line that fits into a header.
func EncodeCopy(c CopyRecord) ([]byte, error) {
	return encodeRecord("the record of a copy", c.check(), copyWire{
		V: recordVersion, Origin: c.Origin, Digest: c.Digest, Projects: c.Projects, Placed: c.Placed, Login: c.Login,
		Kind: c.From.Kind, Principal: orNull(c.From.Principal), Session: orNull(c.From.Session),
		NoticeTo: orNull(c.NoticeTo), NoticeID: c.NoticeID, NoticeEventID: c.NoticeEventID, Move: c.Move,
		OnlyFor: c.OnlyFor,
	})
}

// DecodeCopy reads the record of a copy.
func DecodeCopy(raw []byte) (CopyRecord, error) {
	return decodeRecord("the record of a copy", raw, func(wire copyWire) CopyRecord {
		return CopyRecord{
			Origin: wire.Origin, Digest: wire.Digest, Mentions: Mentions{Projects: wire.Projects, Placed: wire.Placed, Login: wire.Login, OnlyFor: wire.OnlyFor},
			From:     Sender{Kind: wire.Kind, Principal: orZero(wire.Principal), Session: orZero(wire.Session)},
			NoticeTo: orZero(wire.NoticeTo), NoticeID: wire.NoticeID, NoticeEventID: wire.NoticeEventID, Move: wire.Move,
		}
	}, EncodeCopy)
}
