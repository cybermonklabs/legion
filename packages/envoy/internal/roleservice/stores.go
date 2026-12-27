// Package roleservice is the engine of the role service. It answers each call of a role's holder and
// of a sender: it reads the records, asks rolelease for the decision, and writes what that returns. It
// declares the stores that it needs, and knows no NATS type.
package roleservice

import (
	"context"

	"github.com/sjawhar/envoy/rolelease"
)

// Stores are the records of the role service over one connection. A connection that ends takes them
// with it: a write under an old revision must not land in a store that was made again.
type Stores struct {
	// Leases holds the lease of each role, under rolelease.Role.Key.
	Leases Bucket
	// Links holds which session took the place of which, under rolelease.Link.Key, and the key of each
	// role whose holder is suspended, under rolelease.SuspendedKey.
	Links    Bucket
	Presence Presence
	Marks    Marks
	Projects Projects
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
}

// Record is what a read saw of a key. A key without a record has a revision too, for the write that
// makes the record.
type Record struct {
	Found    bool
	Value    []byte
	Revision uint64
}

// Presence says when a process of a session was last seen.
type Presence interface {
	Read(ctx context.Context, session, process string) (rolelease.Presence, error)
}

// Marks says whether a session is suspended.
type Marks interface {
	Read(ctx context.Context, session string) (rolelease.Mark, error)
}

// Projects says whether a project is public. It is Unknown while Dispatch does not say.
type Projects interface {
	Public(ctx context.Context, project string) rolelease.Answer
}
