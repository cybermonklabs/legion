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
	"strconv"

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
// know it cannot read such a record (ErrUnreadable) and shows the copy to nobody.
type Mentions struct {
	Projects []string
	Placed   bool
	Login    native.LoginEntry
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
type CopyRecord struct {
	Origin string
	Digest string
	Mentions
	From          Sender
	NoticeTo      string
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
		if sees(project, nil, m.Public) == Yes {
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

// RenewedCopyID names the new copy that a repeat of a message gets (Send) after a receipt under epoch
// confirmed the copy before it, and the holder of that epoch left the role. First is the id of the message's
// first copy, so no id rests on the id of another new copy.
func RenewedCopyID(first string, epoch uint64) string {
	return digestOf(sha256.New(), "envoy-role-copy-renewed-v1", first, strconv.FormatUint(epoch, 10))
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
}

var randomID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func checkSubject(subject string) error {
	if _, refused := native.RefusedSubjectPart(subject); refused || len(subject) > native.SubjectMaxBytes {
		return fmt.Errorf("%q is no subject", subject)
	}
	return nil
}

func (c CopyRecord) check() error {
	if c.NoticeTo == "" && !c.From.nobody() {
		return fmt.Errorf("%w: it is a %s", ErrNoReader, c.From.Kind)
	}
	switch c.From.Kind {
	case CallerSession, CallerDispatch, CallerDaemon, CallerOperator, CallerUnnamed:
	default:
		return fmt.Errorf("%q is no kind of sender", c.From.Kind)
	}
	if c.From.Principal == "" && c.From.Kind != CallerSession && c.From.Kind != CallerUnnamed {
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
	if !c.Login.Valid() {
		return errors.New("what it asks of the reader's login is in no known form")
	}
	return errors.Join(checkSubject(c.Origin), checkProjects(c.Projects))
}

// EncodeCopy is the stored text of c, one line that fits into a header.
func EncodeCopy(c CopyRecord) ([]byte, error) {
	return encodeRecord("the record of a copy", c.check(), copyWire{
		V: recordVersion, Origin: c.Origin, Digest: c.Digest, Projects: c.Projects, Placed: c.Placed, Login: c.Login,
		Kind: c.From.Kind, Principal: orNull(c.From.Principal), Session: orNull(c.From.Session),
		NoticeTo: orNull(c.NoticeTo), NoticeID: c.NoticeID, NoticeEventID: c.NoticeEventID,
	})
}

// DecodeCopy reads the record of a copy.
func DecodeCopy(raw []byte) (CopyRecord, error) {
	return decodeRecord("the record of a copy", raw, func(wire copyWire) CopyRecord {
		return CopyRecord{
			Origin: wire.Origin, Digest: wire.Digest, Mentions: Mentions{Projects: wire.Projects, Placed: wire.Placed, Login: wire.Login},
			From:     Sender{Kind: wire.Kind, Principal: orZero(wire.Principal), Session: orZero(wire.Session)},
			NoticeTo: orZero(wire.NoticeTo), NoticeID: wire.NoticeID, NoticeEventID: wire.NoticeEventID,
		}
	}, EncodeCopy)
}
