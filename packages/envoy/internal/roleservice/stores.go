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

// Stores are the records of the role service over one connection. A connection that ends takes them
// with it: a write under an old revision must not land in a store that was made again.
type Stores struct {
	// Leases holds the lease of each role, under rolelease.Role.Key.
	Leases Bucket
	// Links holds which session took the place of which, under rolelease.Link.Key, and the key of each
	// role whose holder is suspended, under rolelease.SuspendedKey.
	Links Bucket
	// Outcomes holds what became of each send, under the id of its copy.
	Outcomes Bucket
	// Held is a copy of Leases that follows it. It finds work and fills lists, and nothing is decided
	// from it.
	Held HeldLeases
	// Mail holds the unread messages of every role, under rolelease.Role.Mailbox.
	Mail rolemailbox.Store
	// MaxAnswer is the most bytes that one answer of the service may have.
	MaxAnswer int
	Groups    GroupRecords
	Presence  Presence
	Marks     Marks
	Projects  Projects
	Notices   Notices
	Budget    Budget
}

// Bucket holds one record for each key. The leader of its stream answers each read.
type Bucket interface {
	// Read finds no record only if the leader's index names none. A record that is there and cannot be
	// read is an error.
	Read(ctx context.Context, key string) (Record, error)
	// Write and Delete land only if the key is still as a read saw it, and are false if it is not. An
	// error says nothing about whether they landed.
	Write(ctx context.Context, key string, value []byte, read uint64) (bool, error)
	Delete(ctx context.Context, key string, read uint64) (bool, error)
	// Keys lists the keys that have a record and match filter, as the leader's index has them. It can
	// name a deleted one too.
	Keys(ctx context.Context, filter string) ([]string, error)
}

// Record is what a read saw of a key. A key without a record has a revision too, for the write that
// makes the record.
type Record struct {
	Found    bool
	Value    []byte
	Revision uint64
}

// HeldLeases is a copy of the bucket of the leases.
type HeldLeases interface {
	// All gives the record of each key, of whatever kind. It is an error while the copy is not whole.
	All(ctx context.Context) (map[string][]byte, error)
}

// GroupRecords says who serves the roles.
type GroupRecords interface {
	// Read reads both records at the leader. A record that is missing says SideMissing. Without the
	// small group's nobody knows which roles are in it, so the rest is SideMissing too.
	Read(ctx context.Context) (Groups, error)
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
	// InSmall are the keys of the small group's roles. Every other role belongs to the rest.
	InSmall map[string]bool
	// StoreTime is the store's clock when it answered.
	StoreTime time.Time
}

// Group is the record of one group.
type Group struct {
	Side Side
	// LeasesLostAt and RestoredAt are when its leases were last lost, and when its mail or its links
	// were last restored, zero for never.
	LeasesLostAt time.Time
	RestoredAt   time.Time
}

// Presence says when a process of a session was last seen.
type Presence interface {
	Read(ctx context.Context, session, process string) (rolelease.Presence, error)
	// Known lists the processes that have a record, and those that stopped a short time ago.
	Known(ctx context.Context) (map[Process]bool, error)
}

// Process is one process of a session.
type Process struct{ Session, ID string }

// Marks says whether a session is suspended.
type Marks interface {
	Read(ctx context.Context, session string) (rolelease.Mark, error)
	// Standing gives the mark of each session whose mark stands. It is an error if one can be missing.
	Standing(ctx context.Context) (map[string]rolelease.Mark, error)
}

// Projects says whether a project is public. It is Unknown while Dispatch does not say.
type Projects interface {
	Public(ctx context.Context, project string) rolelease.Answer
}

// Notices sends what the service has to say on its own.
type Notices interface {
	// Store keeps a message for its reader. A message whose id the store has already is dropped there,
	// which is a success.
	Store(ctx context.Context, subject, id string, body []byte) error
	// Push sends a message that nobody keeps.
	Push(ctx context.Context, subject string, body []byte) error
}

// Budget limits the sends of one session.
type Budget interface {
	// Take takes one send, or says how long the session has to wait for the next one.
	Take(ctx context.Context, session string) (wait time.Duration, err error)
}
