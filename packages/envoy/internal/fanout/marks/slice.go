package marks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

// ErrChanged is wrapped by the error of a write of Slice whose key is no longer at the revision that it
// names.
var ErrChanged = errors.New("the key has changed since it was read")

// Stores are the stores under which a slice copies, each by its identity: the mailbox, the log, and the
// store of the sessions' records. An answer that mail does not wait holds under these three alone.
type Stores struct {
	Mailbox, Log, Records string
}

// Digest names the stores in the form of native.MailCopy.Stores.
func (s Stores) Digest() string {
	sum := sha256.Sum256([]byte(s.Mailbox + "\n" + s.Log + "\n" + s.Records))
	return hex.EncodeToString(sum[:16])
}

// Position is a message's number in the log of that identity.
type Position struct {
	Log    string
	Number uint64
}

// List is the last entry on the subject of a session's list. The zero List is a subject without one.
type List struct {
	// IsStated is true for a list, and IsEnded for the end of one.
	IsStated, IsEnded bool
	// Owner is the owner that the session's token named at its sign-in, empty for a session without one.
	Owner    string
	Projects []string
	// Log is the identity of the log in which the session itself stated the list, or in which the end
	// was written.
	Log string
	// IsMove is true for the end that a move to another listener writes.
	IsMove bool
}

// Record is what the read service has stored of a session.
type Record struct {
	// IsMissing is true where there is none. The read service writes one with each list, so a session
	// without one has lost it.
	IsMissing bool
	// Place is the copy up to which the session has handled its mail.
	Place marks.Copy
	// IsUnfinished is true while a mailbox is not finished whose chain in the log ends at this session. It is not
	// finished while the slice that copies for it has not passed the newest of these places: each handover on the way
	// from the replaced session to this one, and this session's own last sign-in. Nor is it while its row names a higher
	// copy than the place up to which the session's record says that it was handled. A name in the record whose chain
	// does not end here counts for nothing.
	IsUnfinished bool
	// Store is the identity of the store in which the session itself stated what it replaces.
	Store string
}

// Records reads what is stored of each session outside fan-out. A value that the server cannot read, or
// that cannot be decoded, is an error that wraps bus.ErrUnreadableSubject, and mail counts as waiting then.
type Records interface {
	// Record is the session's record, at its leader.
	Record(ctx context.Context, session string) (Record, error)
	// IsServedByListener reports whether the session's record of moves says that the listener serves it.
	// The end of its list can still be owed then.
	IsServedByListener(ctx context.Context, session string) (bool, error)
}

// Name names the mark of Owner on Session.
type Name struct {
	Owner, Session string
}

// Slice is what Marks reads and writes of the slice of fan-out that calls it. Marks calls it beside the
// slice's own goroutine, and from several goroutines at once. The methods without a context answer from
// memory.
type Slice interface {
	// Stores are the present stores. The slice knows them before it calls Marks.Started.
	Stores() Stores
	// Passed reports whether the slice has read the log up to end, and has copied for session all that
	// came before it. A loss turns it false again until the slice has caught up.
	Passed(session string, end Position) bool
	// Newest is the number of the session's newest copy, 0 for none. It is false after a start and after a
	// loss until the slice has read the mailbox's numbers again.
	Newest(session string) (uint64, bool)
	// List is the last entry on the subject of the session's list that the slice has read.
	List(session string) List

	// LogEnd is the last message of the log, at its leader.
	LogEnd(ctx context.Context) (Position, error)
	// FirstHeld is the oldest copy that the mailbox holds, of any session, at its leader.
	FirstHeld(ctx context.Context) (marks.Copy, error)
	// LastOfList is the last entry on the subject of the session's list, at the log's leader.
	LastOfList(ctx context.Context, session string) (List, error)
	// Answered are the marks to which the slice holds an answer or projects, at its leader.
	Answered(ctx context.Context) ([]Name, error)
	// Answer is the stored answer to the owner's mark on session, at its leader, by the guard for a
	// missing key.
	Answer(ctx context.Context, owner, session string) (markstore.Value, error)
	// Projects is the stored projects beside that answer, read in the same way.
	Projects(ctx context.Context, owner, session string) (markstore.Value, error)
	// WriteAnswer stores answer, and WriteProjects projects. Each is one message on the condition that its key is at
	// revision, 0 for a missing one, else ErrChanged. At revision 0 the slice asks the guard again right before it
	// writes (bus.CreateIfAbsent), and a value that it finds is ErrChanged: a server can take a key that it lists and
	// cannot read for a missing one. That the slice still has this owner is no condition: a former owner's answer can
	// land before the present one's, whose own write is then refused, and it looks again. A nil value removes the key
	// by a delete marker that goes after an hour, and never comes with revision 0.
	WriteAnswer(ctx context.Context, owner, session string, answer *native.Answer, revision uint64) error
	WriteProjects(ctx context.Context, owner, session string, projects *native.Projects, revision uint64) error
}
