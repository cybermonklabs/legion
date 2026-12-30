package marks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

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

// List is the last entry on the subject of a session's list. The zero List is a subject without one, and also a handover:
// a session that another one replaced has no list of its own any more. A handover that replaced the session's own end
// repeats it, and is read as that end.
//
//   - IsStated is true for a list, and IsEnded for the end of one.
//   - Owner is the owner that the session's token named at its sign-in, empty for a session without one.
//   - Log is the identity of the log in which the session itself stated the list, or in which the end was written.
//   - IsMove is true for the end that a move to another listener writes.
type List struct {
	IsStated, IsEnded bool
	Owner             string
	Log               string
	IsMove            bool
}

// Record is what the read service has stored of a session.
//
//   - IsMissing is true where there is none. The read service writes one with each list, so a session without one has lost it.
//   - Place is the copy up to which the session has handled its mail.
//   - IsUnfinished is true while a mailbox is not finished whose chain in the log ends at this session.
//   - Store is the identity of the store in which the session itself stated what it replaces.
//
// A mailbox is not finished while fan-out has not passed, for the replaced session, the newest of these places: each handover
// on the way from it to this one, and this session's own last sign-in. A slice can be past a place while that one session is
// still behind. The place is then the one that its mark of being behind holds, read after the slice's own.
//
// Nor is a mailbox finished while its row names a higher copy than the higher of two places in the replaced session's own
// record: the one up to which it has handled its mail, and the one up to which others have (others_place). This session's
// record holds only the names of those that it replaced, and a name whose chain does not end here counts for nothing.
type Record struct {
	IsMissing    bool
	Place        marks.Copy
	IsUnfinished bool
	Store        string
}

// Records reads what is stored of each session outside fan-out. A value that the server cannot read, or
// that cannot be decoded, is an error that wraps bus.ErrUnreadableSubject, and mail counts as waiting then.
//
// Record is the session's record, at its leader. IsServedByListener reports whether the session's record of moves says that the
// listener serves it. The end of its list can still be owed then.
type Records interface {
	Record(ctx context.Context, session string) (Record, error)
	IsServedByListener(ctx context.Context, session string) (bool, error)
}

// Name names the mark of Owner on Session.
type Name struct {
	Owner, Session string
}

// Slice is what Marks reads and writes of the slice of fan-out that calls it.
//
// Marks calls it from several goroutines at once, and under no lock of its own. So a slice may hold its own lock while
// it calls NewestRose, ListChanged, Progressed or Started. The methods without a context answer from memory, and never
// wait for a call to NATS. Each call with a context has a deadline. A slice that gets no answer returns the error and
// tries nothing again by itself: Marks does, within a second.
//
// A slice that loses its partition first leaves the Watch (Watch.Detach), then ends the context of Run, then waits
// until Run has returned, and only then forgets its state. A write that is under way then can land later. It is
// harmless, by the condition on its revision and by what the next owner compares and judges anew.
//
// From memory:
//
//   - Stores are the present stores. The slice knows them before it calls Marks.Started, which it does again once one of them
//     is another one: an answer that was judged under the former ones is not written.
//   - Passed reports whether the slice has read the log up to end, and has copied for session all that came before it. A loss
//     turns it false again until the slice has caught up. Newest and List show what a message has changed before Passed covers
//     it, else an agent could be frozen over a copy that nobody has compared.
//   - Newest is the number of the session's newest copy, 0 for none. It is false after a start and after a loss until the slice
//     has read the mailbox's numbers again.
//   - List is the last entry on the subject of the session's list that the slice has read. It is the zero List once the log's
//     first number has passed that entry's, which the slice sees within a minute, and stands again with the next entry: the
//     next owner of the slice would find no list.
//
// From the servers, each at its leader:
//
//   - LogEnd is the last message of the log.
//   - FirstHeld is the oldest copy that the mailbox holds, of any session.
//   - LastOfList is the last entry on the subject of the session's list.
//   - Stored is what fan-out's bucket holds under key, by the guard for a missing key. A key that the leader lists and does not
//     return is the error bus.ErrUnreadableSubject, so IsUnreadable is never true.
//   - Write stores data under key on the condition that the key is at revision, 0 for a missing one. Where it is not, the error
//     wraps markstore.ErrChanged. At revision 0 it asks the guard again right before it writes (bus.CreateIfAbsent), and a
//     value that it finds is markstore.ErrChanged: a server can take a key that it lists and cannot read for a missing one. Nil
//     data removes the key by a delete marker that goes after an hour, and never comes with revision 0.
//
// A write that is refused or gets no answer can still land. Marks reads the key again before it decides anew, so a write of its
// own that landed after all counts as written. That the slice still has this owner is no condition: a former owner's answer can
// land before the present one's, whose own write is then refused, and it looks again.
type Slice interface {
	Stores() Stores
	Passed(session string, end Position) bool
	Newest(session string) (uint64, bool)
	List(session string) List

	LogEnd(ctx context.Context) (Position, error)
	FirstHeld(ctx context.Context) (marks.Copy, error)
	LastOfList(ctx context.Context, session string) (List, error)
	Stored(ctx context.Context, key string) (markstore.Value, error)
	Write(ctx context.Context, key string, data []byte, revision uint64) error
}
