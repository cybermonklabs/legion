package checkins

import (
	"sync/atomic"
	"time"
)

// Clock is the clock that judges check-ins. A check-in waits on no timer and has no deadline: Dispatch
// reads the time and compares it with stored times, so the clock gives the time alone.
type Clock interface {
	Now() time.Time
}

// OffsetClock is a clock moved by an offset that Set changes at any time. A testhooks build judges
// check-ins by one over the real clock, so a browser test or the live rig can bring a due time
// forward while the database's clock, which orders a reminder against posts, stays where it is. It
// gives the time alone: a timer or a deadline of its base would not move with the offset.
type OffsetClock struct {
	base   Clock
	offset atomic.Int64
}

// NewOffsetClock is an OffsetClock over base with no offset.
func NewOffsetClock(base Clock) *OffsetClock { return &OffsetClock{base: base} }

// Set makes the clock read its base moved by d.
func (c *OffsetClock) Set(d time.Duration) { c.offset.Store(int64(d)) }

// Now is the base clock's now moved by the offset.
func (c *OffsetClock) Now() time.Time { return c.base.Now().Add(time.Duration(c.offset.Load())) }
