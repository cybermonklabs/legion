// Package rolemove moves a group of roles between the listeners and the role service.
//
// Next decides each step from what was read, without a clock, a store or a connection. Mover runs it against the two
// sides and the stores of the groups' records. Status is what a person sees of a move, and no step asks it.
package rolemove

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

// ReadState says what became of a question to a store.
type ReadState uint8

const (
	// ReadUnknown is a store without an answer, or one that lists a value that it cannot read.
	ReadUnknown ReadState = iota
	// ReadFound is a store that answered, also if it says that it holds nothing.
	ReadFound
	// ReadMissing is a store that does not exist, by the word of its servers.
	ReadMissing
)

// WriteState says what became of a write.
type WriteState uint8

const (
	// WriteUnknown is a write without an answer. The store can still take it at any later moment.
	WriteUnknown WriteState = iota
	WriteDone
	// WriteRefused is a write that the store did not take and never will.
	WriteRefused
)

// WriteFailure is a refusal that needs no look at its text.
type WriteFailure string

const (
	// FailureWrongSide refuses a write that this side never takes. Nothing was sent.
	FailureWrongSide WriteFailure = "wrong_side"
	// FailureCutoffBusy refuses a write while another one on the same cutoff is still on its way. The same write can go
	// out again a few milliseconds later. A cutoff that has changed refuses without a name.
	FailureCutoffBusy WriteFailure = "cutoff_busy"
	// FailureNoRight refuses a write that the servers do not allow to this login. Nothing was stored.
	FailureNoRight WriteFailure = "no_right"
	// FailureCopyStays refuses the deletion of a copy that the leader lists and cannot delete, as one whose file it has
	// lost. A server that still has the file deletes it all the same, so a later reading can lack the copy. The mover
	// deletes only what it can do without, and each copy once.
	FailureCopyStays WriteFailure = "copy_stays"
)

// WriteResult is the answer to one write. Revision is the sequence that the store gave it. Cause says in words why it was
// refused or has no answer.
type WriteResult struct {
	State    WriteState
	Revision uint64
	Failure  WriteFailure
	Cause    string
}

// NoteRead is what the leader of one store says of a group's record. Revision is that of the last value under the key,
// also where that is no record or a deletion, and 0 where there never was one. At is the time of the store's clock.
type NoteRead struct {
	State    ReadState
	Answer   roles.GroupAnswer
	Revision uint64
	At       time.Time
	Cause    string
}

// NotesRead has both groups' records in both stores: the first store, and then the one with the copy.
type NotesRead struct {
	Small [2]NoteRead
	Rest  [2]NoteRead
}

// NoteWrite puts a group's record into one store, over the value with this Revision in that store and no other. Group is
// bus.RoleGroupSmall or bus.RoleGroupRest.
type NoteWrite struct {
	Group    string
	Store    int
	Revision uint64
	Record   roles.Group
}

// Notes are the two stores of the groups' records. The write into the first one alone decides.
//
// Read asks the leaders. Write writes one store once: it chooses no number, repairs nothing, and leaves the other store
// alone.
type Notes interface {
	Read(ctx context.Context) NotesRead
	Write(ctx context.Context, write NoteWrite) WriteResult
}

// StoreKind is a kind of store with cutoffs.
type StoreKind uint8

const (
	// StoreLog is the listeners' log, with a cutoff for each number that topology.RoleMailStreamOf gives.
	StoreLog StoreKind = iota
	// StoreMailbox is a stream of role mail. Its cutoff has the stream's number, since all roles in it have that one.
	StoreMailbox
	// StoreClaims has the listeners' holder records, and one cutoff.
	StoreClaims
	// StoreLeases has the role service's holder records, and one cutoff.
	StoreLeases
)

// Store is a store with the cutoff that guards it. Number is what topology.RoleMailStreamOf gives for the roles that the
// cutoff is for, and 0 for the holder records.
type Store struct {
	Kind   StoreKind
	Number uint8
}

// String names the store for a person.
func (s Store) String() string {
	switch s.Kind {
	case StoreLog:
		return fmt.Sprintf("the log, number %d", s.Number)
	case StoreMailbox:
		return topology.RoleMailStream(s.Number).Name()
	case StoreClaims:
		return "the listeners' holder records"
	}
	return "the leases"
}

// CutoffValue is one value under a cutoff's name. Number is 0 for an empty cutoff, and where Foreign says that no mover
// wrote the value. Subject is set in a stream of role mail alone, where each value has one of its own.
type CutoffValue struct {
	Number   uint64
	Revision uint64
	At       time.Time
	Foreign  bool
	Subject  string
}

// CutoffRead has the values that a store holds of one cutoff, the oldest first. Keeps is how many of them the store
// keeps: three in the leases, and else one. A cutoff that its leader cannot read leaves the whole side unread.
type CutoffRead struct {
	Store  Store
	Values []CutoffValue
	Keeps  int
}

// CutoffWrite writes a cutoff over the value with the revision Over, 0 for none. Number 0 writes an empty one.
//
// A stream of role mail takes one message for each subject. There the cutoff goes on a subject that ends in its number,
// and Over is the last revision under the pattern that ends in n.*.
type CutoffWrite struct {
	Store  Store
	Number uint64
	Over   uint64
}

// OwnCutoff is the cutoff on which a write is conditional: the store takes the write only while the cutoff's last value is
// the one with this Revision. In a stream of role mail the condition names the pattern that ends in n.*.
type OwnCutoff struct {
	Store    Store
	Number   uint64
	Revision uint64
}

// Position is how far one list of a reading came in a store of messages. Sequence is the last one that the list covers, and
// At the store's time of it. Listed is how many unread messages of the group the leader counts up to there by their
// subjects, and Read how many of them the reading has.
type Position struct {
	Store    Store
	Sequence uint64
	At       time.Time
	Listed   int
	Read     int
}

// Gap is a range of the log below a lane's mark that the listener could not read. Its messages are unread, and stand
// among the others of a reading if State is ReadFound.
type Gap struct {
	Role   rolelease.Role
	Stream string
	First  uint64
	Last   uint64
	State  ReadState
}

// End is the mark at the listener that the end of a message has begun. Store is the one in which the mark lies, and
// Sequence its place there: the mover compares it with its cutoff in that store.
type End struct {
	Reason   string
	Store    Store
	Sequence uint64
}

// Message is a role message that lies unread in a store. ID is the one that its sender gave, and First when it was first
// stored. StoredID, Subject, Sequence and At are those of the message in this store.
//
// Record says who sent it. Its Move is the number of the mover that wrote this copy, and 0 for a message of a sender.
// Name is the name under which a mover wrote this copy, and empty for a message of a sender. Each side keeps it with
// the copy and gives it back. Outcome is what the role service noted of its send, and Mailbox the identity of its stream
// there. Frame is the message itself, which only the sides read.
type Message struct {
	Role     rolelease.Role
	ID       string
	Name     string
	First    time.Time
	Record   rolelease.CopyRecord
	Store    Store
	StoredID string
	Subject  string
	Sequence uint64
	At       time.Time
	End      *End
	Outcome  *rolelease.Outcome
	Mailbox  string
	Frame    []byte
}

// Holder is the record of who holds a role. HandedBack is for a listener's record, which says so without a time.
// RenewedAt and NoProcess are for a record that goes to the listener: when its holder counts as seen last, and that the
// holder renews without naming a process.
type Holder struct {
	Lease      rolelease.Lease
	HandedBack bool
	RenewedAt  time.Time
	NoProcess  bool
}

// Unreadable is a copy in a stream of role mail that the stream's leader lists and cannot read. LeaderAlone says that the
// stream has other servers, which nobody has asked for it. One of them can still have it, so nobody may end it. ID and
// From, the session that sent it, are empty where the outcome of its send is gone too. Ended says that the outcome names
// an end.
type Unreadable struct {
	Role        rolelease.Role
	StoredID    string
	ID          string
	From        string
	Store       Store
	Sequence    uint64
	Subject     string
	LeaderAlone bool
	Ended       bool
}

// Lane is the record of a lane in the log: up to Through its messages are done. Open says that it also names a gap, or an
// end that has begun.
type Lane struct {
	Role     rolelease.Role
	Subject  string
	Revision uint64
	Through  uint64
	Open     bool
}

// SideRead is what the leaders of one side's stores hold of the group. State is ReadFound only if each of them answered.
//
// Cutoffs has every cutoff of the side, also one that never was written: first those of the messages, then that of the
// holders. Messages has each role message of the group that nothing in the stores shows as read, in the order in which
// they were first stored, also one whose end has begun and one that a mover wrote. Of the listeners' log it leaves out
// what they stored for the role service. Holders has each record of a holder, also one that names none. Positions has one
// for each list that the reading made: one for each stream of role mail, and in the log one for each number of a cutoff.
// Those are made one after the other, so their sequences can differ. Lanes and Gaps are the listeners', and Unreadable is
// the role service's.
//
// Ended has the IDs of those of ReadRequest.Sent of which this side can show that they were read or have ended. The side
// looks for them once it has listed Messages, so that one that is read meanwhile stands in one of the two. At the role
// service the outcome shows it, also once the copy is gone. In the log the notice to the sender shows an end, and what the
// consumer of a session has confirmed shows that the session has read a message. The mark of a lane shows neither: a mover
// writes it for what it has carried over too, whoever has read that. What ReadRequest.Place covers is left out.
type SideRead struct {
	State      ReadState
	Cutoffs    []CutoffRead
	Messages   []Message
	Ended      []string
	Holders    []Holder
	Positions  []Position
	Lanes      []Lane
	Gaps       []Gap
	Unreadable []Unreadable
	Cause      string
}

// Sent names a message for which a mover asks whether it has ended. ID is the Name or the StoredID of a mover's copy, or the
// rolelease.CopyID of a message of a sender.
type Sent struct {
	Role rolelease.Role
	ID   string
}

// ReadRequest asks for a side. Small is the list of the small group's roles, which says what belongs to either group.
// Place lets the listener's side leave out the messages that are done by it. The reading comes from a point of each store
// that already holds the cutoffs After. Sent are the messages that the mover asks about, each under its name, and under the
// StoredID of this mover's copy where it can have one. Stopped says that the group stands still: what can be a few seconds
// old, the side takes from the reading before instead of asking for it again.
type ReadRequest struct {
	Small   []string
	Place   rolelease.Place
	After   []OwnCutoff
	Sent    []Sent
	Stopped bool
}

// CopyWrite stores a copy of a message under Message.StoredID, on the mover's own cutoff. Message.Record.Move is the move
// that writes it. In the log the copy goes into the role's default lane.
type CopyWrite struct {
	Cutoff  OwnCutoff
	Message Message
}

// NoticeWrite tells a sender in the log that its message ended, on the mover's own cutoff. A repeat has the same ids.
type NoticeWrite struct {
	Cutoff  OwnCutoff
	Message Message
	Notice  rolelease.Notice
}

// HolderWrite writes who holds a role, on the mover's own cutoff and never on the revision of the record. A lease without
// a holder is written as one that was released, or as the listener's mark of a release, with its last epoch.
type HolderWrite struct {
	Cutoff OwnCutoff
	Holder Holder
}

// MailDelete takes one message out of a stream of role mail by its own subject, without a condition.
type MailDelete struct {
	Store   Store
	Subject string
}

// LaneWrite marks a lane as done up to Through, over the record with this Revision. The new record names no gap and no
// end.
type LaneWrite struct {
	Role     rolelease.Role
	Subject  string
	Revision uint64
	Through  uint64
}

// Side is the listeners' log with their holder records, or the role service's streams of role mail with its leases, each
// for one group. It says what its stores hold, and carries out each write once. It decides nothing, and repeats nothing.
// It is safe for calls at once. The mover has one write on a cutoff under way at a time, so that the messages behind one
// keep their order.
//
// Read asks the leaders. If a store cannot answer from a point that holds the cutoffs of the request, the reading has the
// State ReadUnknown. Read takes the cutoffs of a store before its messages, or both from one point: once a reading shows a
// cutoff, the mover takes the messages beside it for all that were stored before it. Read looks for the ended ones of
// ReadRequest.Sent after it has listed the messages.
//
// WriteCutoff compares the last value of the cutoff. WriteCopy, WriteNotice and WriteHolder compare the mover's own
// cutoff alone, whatever they write over. Delete has no condition, and MarkLane the revision of the lane's record.
// EndUnread writes into the outcome of a copy that it ended unread, and sees to it that its sender and the role's holder
// hear so. An end that the outcome names already stands.
//
// A mailbox refuses a copy that stands there already, and refuses to delete one that no server can read.
//
// The listeners' side answers Delete and EndUnread with FailureWrongSide, since nobody deletes a single message in the
// log. The role service's side answers so to WriteNotice and MarkLane: each notice lies in the log.
//
// Each call returns once ctx ends. An answer that did not come before is WriteUnknown. Nothing else is: a side does not
// say so of a write that it did not send.
type Side interface {
	Read(ctx context.Context, request ReadRequest) SideRead
	WriteCutoff(ctx context.Context, write CutoffWrite) WriteResult
	WriteCopy(ctx context.Context, write CopyWrite) WriteResult
	WriteNotice(ctx context.Context, write NoticeWrite) WriteResult
	WriteHolder(ctx context.Context, write HolderWrite) WriteResult
	Delete(ctx context.Context, write MailDelete) WriteResult
	MarkLane(ctx context.Context, write LaneWrite) WriteResult
	EndUnread(ctx context.Context, unread Unreadable) WriteResult
}
