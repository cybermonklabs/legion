// Package roleservice is the engine of the role service. It answers each call of a role's holder and
// of a sender: it reads the records, asks rolelease for the decision, and writes what that returns. It
// declares the stores that it needs, and knows no NATS type.
package roleservice

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/rolelease"
)

// Stores are the records of the role service over one connection. A connection that ends takes them with it: a
// write under an old revision must not land in a store that was made again.
//
// Leases are under rolelease.Role.Key and Outcomes under the id of their copy. Links holds which session took
// the place of which, under rolelease.Link.Key, the keys of suspended roles, under rolelease.SuspendedKey, the
// answers to the suspend marks, under native.RolesKey, the note of these answers, under rolelease.AnsweredKey, and
// the note of the passes, under rolelease.PassesKey.
// Held is a copy of Leases that finds work and fills lists, and nothing is decided from it.
type Stores struct {
	Leases    Bucket
	Links     LinkStore
	Outcomes  Bucket
	Held      HeldLeases
	Mail      rolemailbox.Store
	MaxAnswer int
	Groups    GroupRecords
	Presence  Presence
	Marks     Marks
	Projects  Projects
	Notices   Notices
}

// Bucket holds one record for each key. The leader of its stream answers each read.
//
// Read finds no record only if the leader's index names none: a record that is there and cannot be read is an
// error. Write lands only if the key is still as a read saw it, and Delete only if this call deletes the record
// and no newer one is there. Their error says nothing about whether they landed. Keys can name a key under which Read
// finds no record.
type Bucket interface {
	Read(ctx context.Context, key string) (Record, error)
	Write(ctx context.Context, key string, value []byte, read uint64) (bool, error)
	Delete(ctx context.Context, key string, read uint64) (bool, error)
	Keys(ctx context.Context, filter string) ([]string, error)
}

// LinkStore is a Bucket that says which store it is. A store that is made again has another identity. An answer to a
// suspend mark of which no good value is left is found, with no value.
type LinkStore interface {
	Bucket
	Identity(ctx context.Context) (string, error)
}

// Record is what a read saw of a key. A key without a record has the revision 0, for the write that makes
// the record.
type Record struct {
	Found    bool
	Value    []byte
	Revision uint64
}

// HeldLeases is a copy of the bucket of the leases, of whatever kind each record is. It is an error while the
// copy is not whole.
type HeldLeases interface {
	All(ctx context.Context) (map[string][]byte, error)
}

// GroupRecords says who serves the roles. A record that is missing says SideMissing, and so does one that nobody
// may follow. Without the small group's nobody knows which roles are in it, so the rest is SideMissing too.
//
// Each record lies in two stores. Heal writes the one that counts into each store that lacks it, and is an error
// if the two do not hold the same records after it.
type GroupRecords interface {
	Read(ctx context.Context) (Groups, error)
	Heal(ctx context.Context) error
}

// Side is who serves a group of roles.
type Side uint8

const (
	// SideMissing is a group without a record. Nobody serves it.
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

// Group is the record of one group. StartedAt is when the move that is not finished yet began, zero for none: a
// group on this service's side may be about to leave it then.
type Group struct {
	Side         Side
	StartedAt    time.Time
	LeasesLostAt time.Time
	RestoredAt   time.Time
}

// Presence says when a process of a session was last seen. Known lists the processes that have a record, and
// those that stopped a short time ago.
type Presence interface {
	Read(ctx context.Context, session, process string) (rolelease.Presence, error)
	Known(ctx context.Context) (map[Process]bool, error)
}

// Process is one process of a session.
type Process struct{ Session, ID string }

// Marks says whether a session is suspended by its owner. A mark that cannot be decoded, and a missing one of an
// owner that has not put its marks right in the present store, is Unknown.
type Marks interface {
	Read(ctx context.Context, name rolelease.MarkName) (rolelease.Mark, error)
	All(ctx context.Context) (AllMarks, error)
}

// AllMarks is every mark that the store lists, one that cannot be read as Unknown. Incomplete names each owner
// whose missing marks are unknown.
type AllMarks struct {
	Marks      map[rolelease.MarkName]rolelease.Mark
	Incomplete []string
}

// Projects says whether a project is public. It is Unknown while Dispatch does not say.
type Projects interface {
	Public(ctx context.Context, project string) rolelease.Answer
}

// Notices sends what the service has to say on its own. Store keeps a message for its reader, and drops one
// whose id it has already, which is a success. Nobody keeps what Push sends.
type Notices interface {
	Store(ctx context.Context, subject, id string, body []byte) error
	Push(ctx context.Context, subject string, body []byte) error
}
