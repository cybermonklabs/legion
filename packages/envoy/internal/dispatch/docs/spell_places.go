package docs

import (
	"context"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// holdBound is H: 1.5 times the longest crafted write measured unsandboxed at production's limits
// (14.07 s on the slowest node type the build cluster gave).
const holdBound = 21100 * time.Millisecond

const holdPathBound = 5 * time.Second

// A waiting read takes the next free place before any waiting write, except a write that has
// waited H for a place, which goes next, so a stream of reads delays a write by at most 2 × H and
// the hold path's bound.
type spellPlaces struct {
	capacity int
	hold     time.Duration
	now      func() time.Time

	mu     sync.Mutex
	held   int
	reads  []*placeWaiter
	writes []*placeWaiter
}

type placeWaiter struct {
	since   time.Time
	ready   chan struct{}
	granted bool
}

func newSpellPlaces(capacity int, hold time.Duration, now func() time.Time) *spellPlaces {
	return &spellPlaces{capacity: max(capacity, 1), hold: hold, now: now}
}

func spellPlaceCapacity() int {
	return max(containerCPULimit()/2, 1)
}

func containerCPULimit() int {
	if quota, period, ok := readCPUMax("/sys/fs/cgroup/cpu.max"); ok {
		return int((quota + period - 1) / period)
	}
	quota, okQuota := readCgroupInt("/sys/fs/cgroup/cpu/cpu.cfs_quota_us")
	period, okPeriod := readCgroupInt("/sys/fs/cgroup/cpu/cpu.cfs_period_us")
	if okQuota && okPeriod && quota > 0 && period > 0 {
		return int((quota + period - 1) / period)
	}
	return runtime.NumCPU()
}

func readCPUMax(path string) (quota, period int64, ok bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, false
	}
	fields := strings.Fields(string(raw))
	if len(fields) != 2 || fields[0] == "max" {
		return 0, 0, false
	}
	quota, errQuota := strconv.ParseInt(fields[0], 10, 64)
	period, errPeriod := strconv.ParseInt(fields[1], 10, 64)
	if errQuota != nil || errPeriod != nil || quota <= 0 || period <= 0 {
		return 0, 0, false
	}
	return quota, period, true
}

func readCgroupInt(path string) (int64, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	value, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	return value, err == nil
}

func (p *spellPlaces) take(ctx context.Context, read bool) (*spellPlace, error) {
	p.mu.Lock()
	if p.held < p.capacity && (read || len(p.reads)+len(p.writes) == 0) {
		p.held++
		p.mu.Unlock()
		return p.place(read), nil
	}
	w := &placeWaiter{since: p.now(), ready: make(chan struct{})}
	if read {
		p.reads = append(p.reads, w)
	} else {
		p.writes = append(p.writes, w)
	}
	p.mu.Unlock()
	select {
	case <-w.ready:
		return p.place(read), nil
	case <-ctx.Done():
		p.mu.Lock()
		if w.granted {
			p.mu.Unlock()
			p.release()
			return nil, ctx.Err()
		}
		p.reads, p.writes = without(p.reads, w), without(p.writes, w)
		p.mu.Unlock()
		return nil, ctx.Err()
	}
}

func without(waiters []*placeWaiter, w *placeWaiter) []*placeWaiter {
	for index, other := range waiters {
		if other == w {
			return append(waiters[:index], waiters[index+1:]...)
		}
	}
	return waiters
}

func (p *spellPlaces) release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	var next *placeWaiter
	switch {
	case len(p.writes) > 0 && p.now().Sub(p.writes[0].since) >= p.hold:
		next, p.writes = p.writes[0], p.writes[1:]
	case len(p.reads) > 0:
		next, p.reads = p.reads[0], p.reads[1:]
	case len(p.writes) > 0:
		next, p.writes = p.writes[0], p.writes[1:]
	}
	if next == nil {
		p.held--
		return
	}
	next.granted = true
	close(next.ready)
}

func (p *spellPlaces) place(read bool) *spellPlace {
	taken := p.now()
	return &spellPlace{places: p, taken: taken, deadline: taken.Add(p.hold), read: read}
}

type spellPlace struct {
	places   *spellPlaces
	taken    time.Time
	deadline time.Time
	read     bool
	run      *spellRun
	once     sync.Once
}

var _ pmdoc.Place = (*spellPlace)(nil)

// Deadline is H after the place was taken.
func (p *spellPlace) Deadline() time.Time { return p.deadline }

func (p *spellPlace) release() {
	if p == nil {
		return
	}
	p.once.Do(p.places.release)
}
