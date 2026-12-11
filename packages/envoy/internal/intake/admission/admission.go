// Package admission bounds simultaneous raw-body and selective-decode materialization per route
// and per stage (incoming vs held). Each (route, stage) has an independent gate so GitHub work
// never blocks Slack work, incoming arrivals never starve held retries, and held waiters are
// admitted oldest-due-first so a large oldest-due record cannot starve behind smaller later ones.
package admission

import (
	"container/heap"
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/intake/delivery"
)

// Production materialization concurrency limits per route and stage.
// Pending-CI already pulls one copy at a time and drops the raw body after projection.
const (
	IncomingGitHubLimit = 2
	IncomingSlackLimit  = 4
	HeldGitHubLimit     = 2
	HeldSlackLimit      = 4
)

// Stage separates incoming durable processing from held-record retries on the same route so
// sustained incoming arrivals cannot starve held retries and busy held workers cannot block
// incoming deliveries.
type Stage uint8

const (
	Incoming Stage = iota
	Held
)

// Limiter holds the four independent per-(route, stage) admission gates for one processor.
type Limiter struct {
	gates [2][2]*Gate
}

// New constructs a Limiter with the production per-(route, stage) limits.
func New() *Limiter {
	l := &Limiter{}
	l.gates[0][Incoming] = NewGate(IncomingGitHubLimit)
	l.gates[0][Held] = NewGate(HeldGitHubLimit)
	l.gates[1][Incoming] = NewGate(IncomingSlackLimit)
	l.gates[1][Held] = NewGate(HeldSlackLimit)
	return l
}

// Gate returns the independent admission gate for route and stage, or nil for an unknown route.
func (l *Limiter) Gate(route delivery.Route, stage Stage) *Gate {
	r, ok := routeIndex(route)
	if !ok || stage > Held {
		return nil
	}
	return l.gates[r][stage]
}

// Acquire waits for a materialization slot on (route, stage) ordered oldest-due-first by
// (orderAt, key), and returns an idempotent release function.
func (l *Limiter) Acquire(ctx context.Context, route delivery.Route, stage Stage, orderAt time.Time, key string) (func(), error) {
	g := l.Gate(route, stage)
	if g == nil {
		return func() {}, nil
	}
	return g.Acquire(ctx, orderAt, key)
}

func routeIndex(route delivery.Route) (int, bool) {
	switch route {
	case delivery.GitHub:
		return 0, true
	case delivery.Slack:
		return 1, true
	default:
		return 0, false
	}
}

// Gate bounds concurrent materialized work for one (route, stage) with strict oldest-due-first
// admission ordering.
type Gate struct {
	mu       sync.Mutex
	limit    int
	active   int
	peak     int
	paused   bool
	nextSeq  uint64
	waiters  waiterHeap
	onAdmit  func(key string, active int)
	onQueued func(key string, waiting int)
}

// NewGate constructs one Gate with concurrency bound limit (at least 1).
func NewGate(limit int) *Gate {
	return &Gate{limit: max(1, limit)}
}

// Limit is the configured concurrency bound for this gate.
func (g *Gate) Limit() int { return g.limit }

// Active returns the current number of admitted slots in flight.
func (g *Gate) Active() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.active
}

// Peak returns the highest observed simultaneous Active count on this gate.
func (g *Gate) Peak() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.peak
}

// Waiting returns the number of callers currently queued waiting for admission.
func (g *Gate) Waiting() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.waiters)
}

// SetObservers registers optional in-process test callbacks invoked when a waiter queues or is
// admitted. Callbacks run outside g.mu.
func (g *Gate) SetObservers(onQueued func(key string, waiting int), onAdmit func(key string, active int)) {
	g.mu.Lock()
	g.onQueued = onQueued
	g.onAdmit = onAdmit
	g.mu.Unlock()
}

// Pause holds all subsequent admissions in the ordered queue until Resume is called.
func (g *Gate) Pause() {
	g.mu.Lock()
	g.paused = true
	g.mu.Unlock()
}

// Resume lifts a pause and wakes queued waiters in oldest-due-first order up to Limit.
func (g *Gate) Resume() {
	g.mu.Lock()
	g.paused = false
	admitted := g.wakeLocked()
	onAdmit := g.onAdmit
	g.mu.Unlock()
	if onAdmit != nil {
		for _, a := range admitted {
			onAdmit(a.key, a.active)
		}
	}
}

type admittedNote struct {
	key    string
	active int
}

// Acquire blocks until this caller is the oldest-due waiter and a slot is free, or ctx ends.
// The returned release function is idempotent.
func (g *Gate) Acquire(ctx context.Context, orderAt time.Time, key string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	g.mu.Lock()
	if !g.paused && g.active < g.limit && len(g.waiters) == 0 {
		g.active++
		if g.active > g.peak {
			g.peak = g.active
		}
		active := g.active
		onAdmit := g.onAdmit
		g.mu.Unlock()
		if onAdmit != nil {
			onAdmit(key, active)
		}
		return g.makeRelease(), nil
	}
	g.nextSeq++
	w := &waiter{
		orderAt: orderAt,
		key:     key,
		seq:     g.nextSeq,
		index:   -1,
		ready:   make(chan struct{}),
	}
	heap.Push(&g.waiters, w)
	waiting := len(g.waiters)
	onQueued := g.onQueued
	g.mu.Unlock()
	if onQueued != nil {
		onQueued(key, waiting)
	}

	select {
	case <-w.ready:
		if ctx.Err() != nil {
			// Context canceled at the same moment the slot was granted; hand it right back so
			// canceled work never consumes a slot.
			g.releaseOne()
			return nil, ctx.Err()
		}
		return g.makeRelease(), nil
	case <-ctx.Done():
		g.mu.Lock()
		if w.granted {
			g.mu.Unlock()
			g.releaseOne()
			return nil, ctx.Err()
		}
		if w.index >= 0 {
			heap.Remove(&g.waiters, w.index)
		}
		g.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (g *Gate) makeRelease() func() {
	var once sync.Once
	return func() {
		once.Do(g.releaseOne)
	}
}

func (g *Gate) releaseOne() {
	g.mu.Lock()
	g.active--
	admitted := g.wakeLocked()
	onAdmit := g.onAdmit
	g.mu.Unlock()
	if onAdmit != nil {
		for _, a := range admitted {
			onAdmit(a.key, a.active)
		}
	}
}

func (g *Gate) wakeLocked() []admittedNote {
	var notes []admittedNote
	for !g.paused && g.active < g.limit && len(g.waiters) > 0 {
		w := heap.Pop(&g.waiters).(*waiter)
		w.granted = true
		g.active++
		if g.active > g.peak {
			g.peak = g.active
		}
		notes = append(notes, admittedNote{key: w.key, active: g.active})
		close(w.ready)
	}
	return notes
}

type waiter struct {
	orderAt time.Time
	key     string
	seq     uint64
	index   int
	granted bool
	ready   chan struct{}
}

type waiterHeap []*waiter

func (h waiterHeap) Len() int { return len(h) }
func (h waiterHeap) Less(i, j int) bool {
	if !h[i].orderAt.Equal(h[j].orderAt) {
		return h[i].orderAt.Before(h[j].orderAt)
	}
	if h[i].key != h[j].key {
		return h[i].key < h[j].key
	}
	return h[i].seq < h[j].seq
}
func (h waiterHeap) Swap(i, j int) {
	h[i], h[j] = h[j], h[i]
	h[i].index, h[j].index = i, j
}
func (h *waiterHeap) Push(x any) {
	w := x.(*waiter)
	w.index = len(*h)
	*h = append(*h, w)
}
func (h *waiterHeap) Pop() any {
	old := *h
	n := len(old)
	w := old[n-1]
	old[n-1] = nil
	w.index = -1
	*h = old[:n-1]
	return w
}
