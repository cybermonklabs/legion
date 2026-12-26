package sessionanswers

import (
	"sync"
	"time"
)

// SlowRead and SlowWithin are the threshold of Latency.Slow and Pause: a read that takes longer
// than SlowRead (800 ms) marks the answers routes slow for SlowWithin (10 s) after it ends.
const (
	SlowRead   = 800 * time.Millisecond
	SlowWithin = 10 * time.Second
)

// Latency records running answers reads and the end of the latest slow read on one process.
// Each answers route, of either version, records each read over the same handler layers and
// on the same clock as its access-log line. Safe for concurrent use.
type Latency struct {
	now func() time.Time

	mu sync.Mutex
	// running holds the begin of each read that has not ended, by the number Begin gave it;
	// last is the number Begin gave last.
	running map[uint64]time.Time
	last    uint64
	// slowEnd is the end of the latest read that took longer than SlowRead, zero before any did.
	slowEnd time.Time
}

// NewLatency is a Latency that reads the time a read begins and ends from now: time.Now in a
// serving process.
func NewLatency(now func() time.Time) *Latency {
	return &Latency{now: now, running: make(map[uint64]time.Time)}
}

// Read is one answers read a Latency times, from Latency.Begin until its End.
type Read struct {
	latency *Latency
	number  uint64
	began   time.Time
}

// Begin records that an answers read begins now, and answers the Read whose End records that it
// ended.
func (l *Latency) Begin() Read {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.last++
	began := l.now()
	l.running[l.last] = began
	return Read{latency: l, number: l.last, began: began}
}

// End records that the read ended now: it runs no longer, and it is the latest slow end when it
// took longer than SlowRead. Each now is read under the mutex, so a later end is never earlier
// than the slow end before it. A read ends once.
func (r Read) End() {
	l := r.latency
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.running, r.number)
	if ended := l.now(); ended.Sub(r.began) > SlowRead {
		l.slowEnd = ended
	}
}

// Slow is whether, at now, a read that took longer than SlowRead ended within SlowWithin before
// now, or a read has run longer than SlowRead and not ended.
func (l *Latency) Slow(now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.slowEnd.IsZero() && now.Sub(l.slowEnd) < SlowWithin {
		return true
	}
	for _, began := range l.running {
		if now.Sub(began) > SlowRead {
			return true
		}
	}
	return false
}
