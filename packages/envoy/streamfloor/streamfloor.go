// Package streamfloor holds the read floor of a JetStream stream: the lowest sequence at which a
// stored-message read that names a subject (next_by_subj) may start. nats-server v2.15.4 answers
// such a read by loading every block from its start to the subject's next message under the
// stream's read lock (fileStore.LoadNextMsg), and every publish to the stream waits behind that
// walk; only the start bounds it. A start at or below the stream's first sequence is no way
// around it: the server then finds the subject's first message through its per-subject index,
// whose first block it moves up only lazily, so for a subject whose early messages left the
// stream it loads every block from that stale first block on (fileStore.numFilteredPendingWithLast,
// fileStore.removePerSubject;
// https://github.com/nats-io/nats-server/blob/v2.15.4/server/filestore.go). So a read naming a
// subject starts at or above the floor, which leaves it at most Bounds.Window and Bounds.Bytes of
// the stream's newest messages to walk. Every such read of Envoy and of the daemon goes through a
// reader that checks Floor.Admits first.
package streamfloor

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	// Window is one hour past the longest keep window of a kept role copy (Envoy's
	// bus.KeptRoleWindowMax), so a read of a copy still kept starts above the floor.
	Window = 4 * time.Hour
	// Bytes is the hub's disk read rate of about 5 MB a second, over one minute.
	Bytes = 300_000_000
	// Reuse is how long a Cache serves a floor: a floor read Reuse ago lies below the floor read
	// now by what the stream stored since, so a read it admits walks at most that much more.
	Reuse = 5 * time.Minute
	// HopReads is how many reads share the stream's newest Bounds.Bytes: the share one read by
	// subject may walk past its start is Bytes/HopReads, about 1 MB with the default bounds.
	HopReads = 300
)

// Bounds are how much of the stream's newest messages a read above the floor may walk: those
// stored within Window of the newest message, and, by the stream's mean message size, its newest
// Bytes. The zero Bounds are Default.
type Bounds struct {
	Window time.Duration
	Bytes  uint64
}

// Default are the bounds of every read in production.
func Default() Bounds { return Bounds{Window: Window, Bytes: Bytes} }

func (b Bounds) orDefault() Bounds {
	if b == (Bounds{}) {
		return Default()
	}
	return b
}

// Floor is a stream's read floor as one read found it.
type Floor struct {
	// Stream is the stream's identity, "" for a stream that carries none.
	Stream string
	// First is the stream's first sequence at the read.
	First uint64
	// Seq is the floor: the lowest sequence a read that names a subject may start at. It is First
	// when the whole stream lies within the bounds.
	Seq uint64
	// At is the store time of the message at Seq, zero when the stream no longer holds it or held
	// no message at the read.
	At time.Time
	// Hop is how many sequences past its start one read by subject may walk: Bounds.Bytes over
	// HopReads by the stream's mean message size at the read, at least 1.
	Hop uint64
}

// Admits reports whether a read that names a subject may start at start: at or above the floor,
// or anywhere when the whole stream lies within the bounds. A Floor no read found admits nothing.
func (f Floor) Admits(start uint64) bool {
	return f.Seq != 0 && (start >= f.Seq || f.Seq <= f.First)
}

// State is what one stream info read says of the stream.
type State struct {
	Stream   string
	First    uint64
	Last     uint64
	LastTime time.Time
	Messages uint64
	Bytes    uint64
}

// Reader reads a stream for Read.
type Reader interface {
	// State is one stream info read.
	State(ctx context.Context) (State, error)
	// SequenceAt is the first message the stream stored at or after t, read by a start_time
	// request that names no subject, which the server answers from each block's time range by
	// loading one block; found is false when the stream stored nothing since t.
	SequenceAt(ctx context.Context, t time.Time) (seq uint64, at time.Time, found bool, err error)
	// TimeAt is the store time of the message at seq, read by that sequence alone; found is false
	// when the stream holds no message there.
	TimeAt(ctx context.Context, seq uint64) (at time.Time, found bool, err error)
}

// ErrStreamMoved is a start_time read that found no message within the window: the newest message
// lies within every window, so that answer means the stream changed under the read, and a caller
// that took it as an empty window would place the floor past every message.
var ErrStreamMoved = errors.New("streamfloor: the stream stored no message since its newest message less the window, so it changed under the read")

// Read reads the floor of the stream r reads, within b (Default when zero): the later of the first
// sequence stored within b.Window of the newest message and the sequence that leaves the newest
// b.Bytes after it by the stream's mean message size. A stream that holds no message admits every
// start.
func Read(ctx context.Context, r Reader, b Bounds) (Floor, error) {
	b = b.orDefault()
	state, err := r.State(ctx)
	if err != nil {
		return Floor{}, fmt.Errorf("streamfloor: read the stream's state: %w", err)
	}
	floor := Floor{Stream: state.Stream, First: state.First, Hop: hop(state, b.Bytes)}
	if state.Last == 0 || state.Messages == 0 || state.LastTime.IsZero() {
		floor.Seq = max(state.First, 1)
		return floor, nil
	}
	seq, at, found, err := r.SequenceAt(ctx, state.LastTime.Add(-b.Window))
	if err != nil {
		return Floor{}, fmt.Errorf("streamfloor: read the first sequence stored within %v of the newest message: %w", b.Window, err)
	}
	if !found {
		return Floor{}, ErrStreamMoved
	}
	floor.Seq, floor.At = seq, at
	bound, ok := ByteBound(state, b.Bytes)
	if !ok || bound <= seq {
		return floor, nil
	}
	at, found, err = r.TimeAt(ctx, bound)
	if err != nil {
		return Floor{}, fmt.Errorf("streamfloor: read the message at %d, the byte bound: %w", bound, err)
	}
	floor.Seq, floor.At = bound, time.Time{}
	if found {
		floor.At = at
	}
	return floor, nil
}

// ByteBound is the sequence that leaves the stream's newest maxBytes after it, counted by the
// stream's mean message size, and false when the whole stream fits in maxBytes.
func ByteBound(state State, maxBytes uint64) (uint64, bool) {
	if state.Bytes <= maxBytes || state.Messages == 0 || state.Last == 0 {
		return 0, false
	}
	within := maxBytes * state.Messages / state.Bytes
	if within >= state.Last {
		return 0, false
	}
	return state.Last + 1 - within, true
}

func hop(state State, maxBytes uint64) uint64 {
	share := maxBytes / HopReads
	if state.Messages == 0 || state.Bytes == 0 {
		return max(share, 1)
	}
	return max(share/max(state.Bytes/state.Messages, 1), 1)
}

// Cache keeps the floor each Bounds last read, for Reuse. The zero Cache is empty.
type Cache struct {
	mu     sync.Mutex
	floors map[Bounds]cached
}

type cached struct {
	floor Floor
	read  time.Time
}

// Floor is the floor within b that c read less than Reuse before now, or else a floor read now
// through r, which c keeps.
func (c *Cache) Floor(ctx context.Context, r Reader, b Bounds, now time.Time) (Floor, error) {
	b = b.orDefault()
	c.mu.Lock()
	kept, ok := c.floors[b]
	c.mu.Unlock()
	if ok && now.Sub(kept.read) < Reuse && !now.Before(kept.read) {
		return kept.floor, nil
	}
	return c.Fresh(ctx, r, b, now)
}

// Fresh reads the floor within b through r now and keeps it.
func (c *Cache) Fresh(ctx context.Context, r Reader, b Bounds, now time.Time) (Floor, error) {
	b = b.orDefault()
	floor, err := Read(ctx, r, b)
	if err != nil {
		return Floor{}, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.floors == nil {
		c.floors = map[Bounds]cached{}
	}
	c.floors[b] = cached{floor: floor, read: now}
	return floor, nil
}

// Clear forgets every floor c keeps.
func (c *Cache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.floors = nil
}
