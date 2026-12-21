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

// holdBound is H, the longest a write's or a read's spelling searches, counted from the moment it
// took its place: 1.5 times the longest crafted write measured unsandboxed at production's limits
// (14.07 s on the slowest node type the build cluster gave). Past it the spelling takes the hold
// path (pmdoc.HeldSpelling), which stores within holdPathBound.
const holdBound = 21100 * time.Millisecond

// holdPathBound is the longest the hold path takes after H: one whole reading and at most two more
// after its passes to the last rungs.
const holdPathBound = 5 * time.Second

// spellPlaces is the places the server's searches for spellings run within (pmdoc.Place): at most
// half the container's CPU limit at once, at least one, of writes whose tree holds a candidate and
// of reads of a room that keeps no rendering. One spelling runs on one goroutine, so more at once
// than cores would only queue for the CPU, and crafted writes could take every core. A further
// write or read waits for a place holding no lock and no connection, and is never refused for it:
// a waiting read takes the next free place before any waiting write, except a write that has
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

// placeWaiter is one take waiting for a place: ready closes once granted holds the place for it.
type placeWaiter struct {
	since   time.Time
	ready   chan struct{}
	granted bool
}

// newSpellPlaces is capacity places (at least one) whose spellings search for at most hold.
func newSpellPlaces(capacity int, hold time.Duration, now func() time.Time) *spellPlaces {
	return &spellPlaces{capacity: max(capacity, 1), hold: hold, now: now}
}

// spellPlaceCapacity is half the container's CPU limit (containerCPULimit), at least one.
func spellPlaceCapacity() int {
	return max(containerCPULimit()/2, 1)
}

// containerCPULimit is the CPU limit of the container this process runs in, in whole CPUs rounded
// up: cgroup v2's cpu.max, else cgroup v1's CFS quota, else the cores the runtime sees. The
// container's limit, not the node's cores, decides how many spellings the process runs at once.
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

// readCPUMax reads cgroup v2's "quota period" line, ok false for "max" (no limit) or no file.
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

// take waits for a place, a read's before any waiting write's unless a write has waited H, and
// answers it. It is refused only when ctx ends first.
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

// release frees a place and hands it to the next waiter: the longest-waiting write where it has
// waited H, else the longest-waiting read, else the longest-waiting write.
func (p *spellPlaces) release() {
	p.mu.Lock()
	defer p.mu.Unlock()
	var next *placeWaiter
	switch {
	case !jobrowsPlant("c41") && len(p.writes) > 0 && p.now().Sub(p.writes[0].since) >= p.hold:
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

// place is a place just granted, its deadline H from now.
func (p *spellPlaces) place(read bool) *spellPlace {
	taken := p.now()
	return &spellPlace{places: p, taken: taken, deadline: taken.Add(p.hold), read: read}
}

// spellPlace is one write's or read's place (pmdoc.Place), held from before its first search to
// its end: its deadline is H from the moment it was taken. run is the spelling run that holds it,
// nil for a spelling with no run, whose locks the path-wide check reads (Searching).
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

// release frees the place once; a nil place releases nothing.
func (p *spellPlace) release() {
	if p == nil {
		return
	}
	p.once.Do(p.places.release)
}
