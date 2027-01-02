// Package roleservice is the engine of the role service. It answers each call of a role's holder and
// of a sender: it reads the records, asks rolelease for the decision, and writes what that returns. It
// declares the stores that it needs, and knows no NATS type.
package roleservice

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/rolelease"
)

// ErrAway is the error of each call to a store whose servers are away. Whoever opens the stores logs that once, so the
// engine logs no call and no pass that ends with it.
var ErrAway = errors.New("the servers of the store are away")

// Stores are the records of the role service over the connections of which Stands says whether each of them still
// stands. One that ends takes them all with it: a write under an old revision must not land in a store that was made
// again, and nobody may act on what was read before. Stores without a connection leave Stands nil.
//
// LeasesCutoff reads the last cutoff of a group among the leases at the leader, and changes nothing. It is an error
// while nobody can say which one stands.
//
// LeasesTime asks for the clock of the servers of the leases, which date the mail too. It is nil where these are the
// servers of the groups, whose records come with their clock.
//
// Leases are under rolelease.Role.Key and Outcomes under the id of their copy. Links holds which session took
// the place of which, under rolelease.Link.Key. Held is a copy of Leases that finds work and fills lists, and
// nothing is decided from it.
//
// GiveUpStop gives a group back to the side that it leaves, if its record still stops it under this number and
// rolelease.GiveUpStop allows it. EndDeadMove takes the start time and the goal out of a group's record if
// rolelease.MoveDied says so of the record that stands then. If another writer is first, each of the two writes
// nothing, and that is no error.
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
	Stands    func() bool

	LeasesCutoff func(ctx context.Context, group contracts.CutoffGroup) (rolelease.Cutoff, error)
	LeasesTime   func(ctx context.Context) (time.Time, error)
	GiveUpStop   func(ctx context.Context, group contracts.CutoffGroup, number uint64, known time.Duration) error
	EndDeadMove  func(ctx context.Context, group contracts.CutoffGroup) error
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
// can have changed already, and it has if Goal, to which the move goes, is the Side. Number is higher at each write of the record, 0 for a record that states none.
type Group struct {
	Side         Side
	From         Side
	Goal         Side
	StartedAt    time.Time
	LeasesLostAt time.Time
	RestoredAt   time.Time
	Number       uint64

	name contracts.CutoffGroup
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
