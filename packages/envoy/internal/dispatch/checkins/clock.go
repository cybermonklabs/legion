package checkins

import (
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// OffsetClock is a clock moved by an offset that Set changes at any time. A testhooks build judges
// check-ins by one over the real clock, so a browser test or the live rig can bring a due time
// forward while the database's clock, which orders a reminder against posts, stays where it is.
type OffsetClock struct {
	clock.Clock
	offset atomic.Int64
}

// NewOffsetClock is an OffsetClock over base with no offset.
func NewOffsetClock(base clock.Clock) *OffsetClock { return &OffsetClock{Clock: base} }

// Set makes the clock read its base moved by d.
func (c *OffsetClock) Set(d time.Duration) { c.offset.Store(int64(d)) }

// Now is the base clock's now moved by the offset.
func (c *OffsetClock) Now() time.Time { return c.Clock.Now().Add(time.Duration(c.offset.Load())) }
