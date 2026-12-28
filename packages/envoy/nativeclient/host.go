package nativeclient

import (
	"context"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Role names a role in its project: {"ACME", "reviewer"}, never "ACME.reviewer".
type Role struct {
	Project string
	Name    string
}

func (r Role) String() string { return r.Project + "." + r.Name }

// Host is the program that a Session gives its mail to. The package's documentation says what a host
// has to do. The session calls both methods for one role from one goroutine, one after the other, so
// their order is the order of what they say.
type Host interface {
	// Give hands the host one item and returns at once. The host answers later, or before it returns,
	// by answer, from any goroutine. The first answer to an item counts, and a later one changes
	// nothing. What answer returns is the number of "not now"s of the role, this one among them: from
	// then on the host answers NotNow to each item whose PutOffs is lower. An error counts as a
	// "not now". ctx ends when the session no longer waits for the answer.
	Give(ctx context.Context, item Item, answer func(Answer) (putOffs uint64)) error
	// Tell tells the host what became of a role or of the session, and returns at once. It does not
	// wait for the answers to items that the host has.
	Tell(Word)
}

// Item is a copy of a message, or a gap in the role's mail.
type Item struct {
	Role Role
	// Copy is the message, nil for a gap.
	Copy *Copy
	// Gap is when mail of the role last expired unread or can have been lost, the zero time for a copy.
	// It comes again until the host has answered Handled, also after a restart.
	Gap time.Time
	// PutOffs is how many "not now"s of the role the session had taken in when it started this call.
	PutOffs uint64
}

// Copy is one stored message of a role.
type Copy struct {
	// ID names the message. A repeat has the same one.
	ID       string
	StoredAt time.Time
	// Repeat says that an earlier holder of the role may have handled the message.
	Repeat bool
	// Digest is the message's publication digest.
	Digest        string
	OriginSubject string
	OriginProject string
	// Body is the stored text, byte for byte, and Envelope is what it says.
	Body     string
	Envelope listenerwire.Envelope
}

// Answer is a host's answer to an item. The zero Answer is NotNow.
type Answer struct {
	handled bool
	reason  string
}

// NotNow puts the item off: it comes again, before every later one.
var NotNow Answer

// Handled says that the host's own record of the item is durable, now or since an earlier time.
var Handled = Answer{handled: true}

// Never refuses the item for good. The sender hears of it with reason. The service takes no reason that
// is empty, is not UTF-8 or is the library's own native.AgentInputRefused: the first and the last become
// "refused", and U+FFFD stands for bytes that are no text.
func Never(reason string) Answer {
	reason = strings.ToValidUTF8(reason, "\uFFFD")
	if reason == "" || reason == native.AgentInputRefused {
		reason = "refused"
	}
	return Answer{reason: reason}
}

// WordKind is what a Word says.
type WordKind string

const (
	// WordHeld says that the session holds the role.
	WordHeld WordKind = "held"
	// WordPending says that another process of the session still counts as the role's holder. The
	// session claims the role again by itself.
	WordPending WordKind = "pending"
	// WordLost says that the session does not hold the role, and claims it again only where the host asks,
	// or has asked and has no answer yet.
	// Word.Holder says who holds it, where the session may know it.
	WordLost WordKind = "lost"
	// WordNotAllowed says that the session's rights do not reach the role's project, or that it may not
	// claim roles.
	WordNotAllowed WordKind = "not_allowed"
	// WordNewerFormat says that a message of the role waits for a newer release of this library.
	WordNewerFormat WordKind = "newer_format"
	// WordStill says that nothing of the role, or the session's heartbeat, has had an answer since
	// Word.Since, two minutes ago or longer.
	WordStill WordKind = "still"
	// WordMoves ends a WordStill.
	WordMoves WordKind = "moves"
	// WordNoRights says that the session was given no rights, so no role of it gets mail until SetRights
	// gives it some.
	WordNoRights WordKind = "no_rights"
	// WordHeartbeatRefused says that the session is not present: the read service refuses its heartbeat,
	// or a field of its presence does not fit. Word.Reason is the service's code or the field's name.
	WordHeartbeatRefused WordKind = "heartbeat_refused"
)

// Word is one thing that a host is told, once for each time that it becomes true. A word about the
// session itself has the zero Role.
type Word struct {
	Kind   WordKind
	Role   Role
	Holder *native.RoleLeaseHolder
	Since  time.Time
	Reason string
}
