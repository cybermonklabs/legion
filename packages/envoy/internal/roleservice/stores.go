// Package roleservice is the engine of the role service. It answers each call of a role's holder and
// of a sender: it reads the records, asks rolelease for the decision, and writes what that returns. It
// declares the stores that it needs, and knows no NATS type.
package roleservice

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/rolelease"
)

// Stores are the records of the role service over one connection. A connection that ends takes them with it: a
// write under an old revision must not land in a store that was made again.
//
// Leases are under rolelease.Role.Key and Outcomes under the id of their copy. Links holds which session took
// the place of which, under rolelease.Link.Key. Held is a copy of Leases that finds work and fills lists, and
// nothing is decided from it. Holders marks each change of a lease's holder before the lease changes.
type Stores struct {
	Leases    Bucket
	Links     Bucket
	Outcomes  Bucket
	Held      HeldLeases
	Mail      rolemailbox.Store
	MaxAnswer int
	Groups    GroupRecords
	Presence  Presence
	Projects  Projects
	Notices   Notices
	Holders   HolderMarks
}

// Bucket holds one record for each key. The leader of its stream answers each read.
//
// Read finds no record only if the leader's index names none: a record that is there and cannot be read is an
// error, and it is rolelease.ErrUnreadable while no value of the key that the store keeps can be read. Write
// lands only if the key is still as a read saw it, and Delete only if this call deletes the record and no newer
// one is there. Their error says nothing about whether they landed. Keys can name a key under which Read finds
// no record.
type Bucket interface {
	Read(ctx context.Context, key string) (Record, error)
	Write(ctx context.Context, key string, value []byte, read uint64) (bool, error)
	Delete(ctx context.Context, key string, read uint64) (bool, error)
	Keys(ctx context.Context, filter string) ([]string, error)
}

// Record is what a read saw of a key. A key without a record has the revision 0, for the write that makes
// the record. LostAt is the last loss of the leases that the process has read of when it gives a lease, which can
// be later than the one in the group's record that an act goes by.
type Record struct {
	Found    bool
	Value    []byte
	Revision uint64
	LostAt   time.Time
}

// HeldLeases is a copy of the bucket of the leases, of whatever kind each record is. It is an error while the
// copy is not whole.
type HeldLeases interface {
	All(ctx context.Context) (map[string][]byte, error)
}

// GroupRecords says who serves the roles. Without the small group's record nobody knows which roles are in it, so the
// rest is SideMissing too.
//
// The records can lie in more than one place, so that a loss of one stops no role. Each minute pass asks
// MakeWhole to repair such a loss. It changes nothing that Read says, and only copies what one of the places has.
type GroupRecords interface {
	Read(ctx context.Context) (Groups, error)
	MakeWhole(ctx context.Context) error
}

// Side is who serves a group of roles.
type Side uint8

const (
	// SideMissing is a group without a record that counts, so nobody serves it: it has none, it is older than one that
	// was read, another one contradicts it, or a later release wrote it.
	SideMissing Side = iota
	// SideMoving is a group that nobody serves now.
	SideMoving
	SideListener
	SideService
)

// Groups is what both records say.
type Groups struct {
	Small, Rest Group
	InSmall     map[string]bool
	StoreTime   time.Time
}

// Group is the record of one group. From is the side that a group in SideMoving leaves, SideMissing for a
// group that does not move. StartedAt is when a move that is not finished yet began, zero for none: the side
// can have changed already. Number is higher at each write of the record, 0 for a record that states none.
type Group struct {
	Side         Side
	From         Side
	StartedAt    time.Time
	LeasesLostAt time.Time
	RestoredAt   time.Time
	Number       uint64
}

// Presence says when a process of a session was last seen. Known lists the processes that have a record, and
// those that stopped a short time ago.
type Presence interface {
	Read(ctx context.Context, session, process string) (rolelease.Presence, error)
	Known(ctx context.Context) (map[Process]bool, error)
}

// Process is one process of a session.
type Process struct{ Session, ID string }

// Projects says whether a project is public. It is Unknown while Dispatch does not say. Private lists the projects
// that are private now. It is an error while nobody can say that of one of them.
type Projects interface {
	Public(ctx context.Context, project string) rolelease.Answer
	Private(ctx context.Context) ([]string, error)
}

// Notices sends what the service has to say on its own. Store keeps a message for its reader, and drops one
// whose id it has already, which is a success. Nobody keeps what Push sends.
type Notices interface {
	Store(ctx context.Context, subject, id string, body []byte) error
	Push(ctx context.Context, subject string, body []byte) error
}

// HolderMarks keeps a mark of each change of a role's holder, under the role's key (rolelease.Role.Key), each after
// the one before it. A change of the lease's holder is marked before the lease is written, and a listener that reads
// the last mark before it asks who holds the role sends to the holder only where the mark names it.
//
// Last is the last mark of a role, with the sequence 0 for none. Write stores move only while after is the sequence
// of the role's last mark, 0 for none, and answers the sequence of its own. It is ErrHolderMoved while another mark
// is the last one, and then stores nothing. Its other errors say nothing about whether it landed.
type HolderMarks interface {
	Last(ctx context.Context, role string) (HolderMark, error)
	Write(ctx context.Context, move HolderMove, after uint64) (uint64, error)
}

// HolderMark is the last mark of a role: its sequence, 0 for none, the session that it names as the holder, empty
// for none, and the time after which its writer sends no write of the lease.
type HolderMark struct {
	Sequence uint64
	Next     string
	GiveUpAt time.Time
}

// HolderMove is one change of who holds a role: the role's key, the session that held it and the one that takes it,
// each empty for none, when the change was decided, and the time after which its writer sends no write of the lease.
type HolderMove struct {
	Role, Previous, Next string
	At, GiveUpAt         time.Time
}

// ErrHolderMoved is the answer of HolderMarks.Write where the mark that it names is no longer the role's last.
var ErrHolderMoved = errors.New("another change of the role's holder was marked first")
