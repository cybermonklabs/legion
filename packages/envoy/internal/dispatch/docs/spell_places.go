package docs

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/poolguard"
)

const holdBound = 21100 * time.Millisecond

const holdPathBound = 5 * time.Second

type spellPlaces struct {
	capacity int
	hold     time.Duration
	now      func() time.Time
	check    *placeCheck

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
	return &spellPlaces{capacity: max(capacity, 1), hold: hold, now: now, check: placeChecks.Load()}
}

var placeChecks atomic.Pointer[placeCheck]

type placeCheck struct {
	mu     sync.Mutex
	held   map[placeHolder]int
	faults []string
}

type placeHolder struct {
	places *spellPlaces
	owner  any
}

func newPlaceCheck() *placeCheck { return &placeCheck{held: map[placeHolder]int{}} }

func (c *placeCheck) asks(ctx context.Context, places *spellPlaces) []placeHolder {
	if c == nil {
		return nil
	}
	var holders []placeHolder
	if request := poolguard.RequestOf(ctx); request != nil {
		holders = append(holders, placeHolder{places: places, owner: request})
	}
	if run := spellRunFrom(ctx); run != nil {
		holders = append(holders, placeHolder{places: places, owner: run})
	}
	ledger := ledgerFrom(ctx)
	joined := len(holders) > 0 && ledger != nil && ledger.tx != nil && !ledger.sealed
	c.mu.Lock()
	defer c.mu.Unlock()
	if joined || poolguard.HoldsPooledConnection(ctx) {
		c.faults = append(c.faults, "work that may need a spelling place holds a database connection, and any owner lock it took\n"+callStack())
	}
	if slices.ContainsFunc(holders, func(holder placeHolder) bool { return c.held[holder] > 0 }) {
		c.faults = append(c.faults, "a request that holds a spelling place began work that may need another\n"+callStack())
	}
	return holders
}

func (c *placeCheck) count(holders []placeHolder, by int) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, holder := range holders {
		if c.held[holder] += by; c.held[holder] == 0 {
			delete(c.held, holder)
		}
	}
}

func (p *spellPlaces) mayTake(ctx context.Context, read bool) {
	if p == nil || p.check == nil {
		return
	}
	if _, joined := txFromContext(ctx); read && joined && spellRunFrom(ctx) != nil {
		return
	}
	p.check.asks(ctx, p)
}

func callStack() string {
	pcs := make([]uintptr, 128)
	walk := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
	var stack strings.Builder
	for {
		frame, more := walk.Next()
		fmt.Fprintf(&stack, "%s\n\t%s:%d\n", frame.Function, frame.File, frame.Line)
		if !more {
			return stack.String()
		}
	}
}

func spellPlaceCapacity() int {
	if quota, period, ok := readCPUMax("/sys/fs/cgroup/cpu.max"); ok {
		return spellPlacesUnder(quota, period)
	}
	quota, okQuota := readCgroupInt("/sys/fs/cgroup/cpu/cpu.cfs_quota_us")
	period, okPeriod := readCgroupInt("/sys/fs/cgroup/cpu/cpu.cfs_period_us")
	if okQuota && okPeriod && quota > 0 && period > 0 {
		return spellPlacesUnder(quota, period)
	}
	return spellPlacesUnder(int64(runtime.NumCPU()), 1)
}

func spellPlacesUnder(quota, period int64) int {
	return int(max(quota/(2*period), 1))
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
	holders := p.check.asks(ctx, p)
	p.mu.Lock()
	if p.held < p.capacity && (read || len(p.reads)+len(p.writes) == 0) {
		p.held++
		p.mu.Unlock()
		return p.place(read, holders), nil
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
		return p.place(read, holders), nil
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

func (p *spellPlaces) place(read bool, holders []placeHolder) *spellPlace {
	p.check.count(holders, 1)
	taken := p.now()
	return &spellPlace{places: p, taken: taken, deadline: taken.Add(p.hold), read: read, holders: holders}
}

type spellPlace struct {
	places   *spellPlaces
	taken    time.Time
	deadline time.Time
	read     bool
	run      *spellRun
	holders  []placeHolder
	once     sync.Once
}

var _ pmdoc.Place = (*spellPlace)(nil)

// Deadline is H after the place was taken.
func (p *spellPlace) Deadline() time.Time { return p.deadline }

func (p *spellPlace) release() {
	if p == nil {
		return
	}
	p.once.Do(func() {
		p.places.check.count(p.holders, -1)
		p.places.release()
	})
}
