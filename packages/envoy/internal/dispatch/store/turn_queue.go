package store

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"
)

type turnMode int

const (
	turnShared turnMode = iota + 1
	turnExclusive
)

func (m turnMode) conflicts(other turnMode) bool {
	return m != 0 && other != 0 && (m == turnExclusive || other == turnExclusive)
}

type turnState int

const (
	turnTrying turnState = iota
	turnWaiting
	turnLoading
	turnInLine
	turnWorking
)

// TurnLimits bounds the writers of a process that wait for their turn (Pool.BeginInTurn). Wait is how
// long one request waits in all, over each of its transactions, before its first commit, and Requests
// is how many requests wait for one owner. Zero is no limit for either. Places is how many writers, for
// all locks together, wait at a lock in Postgres, each with a connection: eight, or one less than
// the pool has. The others are of a step of the server (Pool.InBackground): GiveWay is how long it
// lets each write go before it, Round is how long it waits for several locks before it begins again
// with fewer, Partial is how long it waits in Postgres with some of its locks, and Hold is how long
// it keeps its locks where it states no time.
type TurnLimits struct {
	Wait     time.Duration
	Requests int
	Places   int
	GiveWay  time.Duration
	Round    time.Duration
	Partial  time.Duration
	Hold     time.Duration
}

var defaultTurnLimits = TurnLimits{
	Places: 8, GiveWay: 5 * time.Second, Round: 10 * time.Second, Partial: 5 * time.Second, Hold: 5 * time.Second,
}

func turnLimitsOf(connections int32) TurnLimits {
	limits := defaultTurnLimits
	limits.Places = max(1, min(limits.Places, int(connections)-1))
	return limits
}

type turnQueue struct {
	mu      sync.Mutex
	limits  TurnLimits
	last    uint64
	places  int
	byLock  map[turnLock][]*turn
	loads   map[turnLock]*turn
	yielded map[*turn]bool

	holdsEnded map[[2]string]holdEnds
	metrics    *turnMetrics
}

type turn struct {
	number  uint64
	request *turnRequest
	state   turnState
	known   map[turnLock]turnMode
	claims  map[turnLock]turnMode
	order   []turnLock
	asks    map[turnLock]turnAsk
	waits   map[turnLock]bool
	load    turnLock
	wake    chan struct{}
	writer  string
	granted time.Time
	holds   int
	ended   bool
	outside bool
	placed  bool
	step    bool
	busy    map[turnLock]bool
	letsGo  uint64
}

func newTurnQueue(limits TurnLimits) *turnQueue {
	return &turnQueue{
		limits: limits, byLock: map[turnLock][]*turn{}, loads: map[turnLock]*turn{},
		yielded: map[*turn]bool{}, holdsEnded: map[[2]string]holdEnds{},
	}
}

func (q *turnQueue) join(request *turnRequest, load *TurnLoad) *turn {
	q.mu.Lock()
	defer q.mu.Unlock()
	t := &turn{
		number:  request.keptNumber(func() uint64 { q.last++; return q.last }),
		request: request,
		writer:  request.writer(),
		known:   map[turnLock]turnMode{},
		claims:  map[turnLock]turnMode{},
		asks:    map[turnLock]turnAsk{},
		waits:   map[turnLock]bool{},
		busy:    map[turnLock]bool{},
		wake:    make(chan struct{}, 1),
	}
	if load != nil {
		q.learnLoad(t, load)
	}
	return t
}

func (q *turnQueue) blocks(t *turn, lock turnLock, mode turnMode) bool {
	return q.blocksBut(nil, t, lock, mode)
}

func (q *turnQueue) blocksBut(left, t *turn, lock turnLock, mode turnMode) bool {
	for _, other := range q.byLock[lock] {
		if other == t || other == left {
			continue
		}
		claimed := other.claims[lock]
		if claimed.conflicts(mode) || claimed != 0 && other.state == turnInLine && other.busy[lock] {
			return true
		}
		if other.state != turnWorking && other.known[lock].conflicts(mode) && q.isBefore(other, t) && !q.standsAside(other, lock) {
			return true
		}
	}
	return false
}

func (q *turnQueue) isBefore(t, other *turn) bool {
	switch {
	case other.passes(t):
		return false
	case t.passes(other) && q.mayGoBut(other, t):
		return true
	}
	return t.number < other.number
}

func (t *turn) passes(step *turn) bool {
	if t.step || t.number > step.letsGo {
		return false
	}
	for lock := range step.busy {
		if mode := t.known[lock]; mode == turnExclusive || mode == turnShared && t.busy[lock] {
			return false
		}
	}
	return true
}

func (q *turnQueue) mayGo(t *turn) bool { return q.mayGoBut(nil, t) }

func (q *turnQueue) mayGoBut(left, t *turn) bool {
	if t.load != (turnLock{}) && q.blocksBut(left, t, t.load, turnExclusive) {
		return false
	}
	for lock, mode := range t.known {
		if q.blocksBut(left, t, lock, mode) {
			return false
		}
	}
	return true
}

func (q *turnQueue) yield(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t.letsGo = q.last
	q.yielded[t] = true
	q.wakeOn(t.order)
}

func (q *turnQueue) waitsInMemory(t *turn) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	clear(t.busy)
	for lock, mode := range t.known {
		if q.takenBefore(t, lock, mode) {
			t.busy[lock] = true
		}
	}
	return len(t.busy) > 0
}

func (q *turnQueue) takenBefore(t *turn, lock turnLock, mode turnMode) bool {
	return slices.ContainsFunc(q.byLock[lock], func(other *turn) bool {
		before := other.claims[lock]
		if before == 0 && other.state != turnWorking && other.number < t.number {
			before = other.known[lock]
		}
		return other != t && before.conflicts(mode)
	})
}

func (q *turnQueue) noteBusy(t *turn, locks []turnLock) {
	q.mu.Lock()
	defer q.mu.Unlock()
	clear(t.busy)
	for _, lock := range locks {
		t.busy[lock] = true
	}
}

func (q *turnQueue) noteStood(t *turn, held []turnLock, busy turnLock) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, lock := range held {
		delete(t.busy, lock)
	}
	if busy != (turnLock{}) {
		t.busy[busy] = true
	}
}

func (q *turnQueue) learn(t *turn, lock turnLock, mode turnMode, ask turnAsk) {
	if t.known[lock] == 0 {
		t.order = append(t.order, lock)
		t.asks[lock] = ask
		q.byLock[lock] = append(q.byLock[lock], t)
	}
	t.known[lock] = max(t.known[lock], mode)
}

func (q *turnQueue) claim(t *turn, locks []turnLock, mode turnMode, reached int) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	ask := turnAsk{rank: reached + 1, several: len(locks) > 1}
	if locks[0].ofOwner() {
		ask = turnAsk{rank: turnRanks[locks[0].owner.Kind], several: true}
		for _, lock := range locks[1:] {
			ask.rank = min(ask.rank, turnRanks[lock.owner.Kind])
		}
	}
	clear(t.busy)
	for _, lock := range locks {
		q.learn(t, lock, mode, ask)
		if t.claims[lock] < t.known[lock] && q.blocks(t, lock, t.known[lock]) {
			t.busy[lock] = true
		}
	}
	if len(t.busy) > 0 {
		return false
	}
	for _, lock := range locks {
		t.claims[lock] = t.known[lock]
	}
	return true
}

func (q *turnQueue) claimKnown(t *turn, inLine bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.mayGo(t) || inLine && !t.outside && q.places >= q.limits.Places {
		return false
	}
	t.state = turnTrying
	if inLine {
		t.state, t.placed = turnInLine, !t.outside
	}
	if t.placed {
		q.places++
		q.metrics.placesInUse(q.places)
	}
	for lock, mode := range t.known {
		t.claims[lock] = mode
	}
	return true
}

func (q *turnQueue) giveBack(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.leavePlace(t)
	t.state = turnWaiting
	clear(t.claims)
	q.wakeOn(t.order)
}

func (q *turnQueue) leavePlace(t *turn) {
	if t.placed {
		t.placed = false
		q.places--
		q.metrics.placesInUse(q.places)
	}
	if t.state == turnLoading {
		delete(q.loads, t.load)
	}
}

func (q *turnQueue) grant(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.leavePlace(t)
	t.state, t.granted = turnWorking, time.Now()
	q.wakeOn(t.order)
}

func (q *turnQueue) waited(t *turn, outcome string, took time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.metrics.waited(t.writer, outcome, took)
}

func (q *turnQueue) hold(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t.holds++
}

func (q *turnQueue) release(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t.holds--
	q.leaveEnded(t)
}

func (q *turnQueue) end(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t.ended = true
	q.leaveEnded(t)
}

func (q *turnQueue) leaveEnded(t *turn) {
	if !t.ended || t.holds > 0 {
		return
	}
	q.leavePlace(t)
	t.state = turnWorking
	delete(q.yielded, t)
	order := t.order
	t.order = nil
	q.leave(t, order)
	q.wakeOn(order)
}

func (q *turnQueue) leave(t *turn, locks []turnLock) {
	if !t.granted.IsZero() {
		q.metrics.kept(t.writer, time.Since(t.granted))
		t.granted = time.Time{}
	}
	for _, lock := range locks {
		if q.loads[lock] == t {
			delete(q.loads, lock)
		}
		left := slices.DeleteFunc(q.byLock[lock], func(other *turn) bool { return other == t })
		if len(left) == 0 {
			delete(q.byLock, lock)
		} else {
			q.byLock[lock] = left
		}
	}
}

func (q *turnQueue) wakeOn(locks []turnLock) {
	for _, lock := range locks {
		for _, other := range q.byLock[lock] {
			q.wakeFree(other)
		}
	}
	for step := range q.yielded {
		q.wakeFree(step)
	}
}

func (q *turnQueue) wakeFree(t *turn) {
	if t.state == turnWaiting && q.mayGo(t) {
		select {
		case t.wake <- struct{}{}:
		default:
		}
	}
}

func (q *turnQueue) admit(t *turn) (full turnLock, admitted bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	limited := q.limits.Requests > 0 && t.request.limited()
	for _, lock := range t.order {
		if t.waits[lock] {
			continue
		}
		if limited && lock.ofOwner() && q.requestsFor(lock) >= q.limits.Requests {
			return lock, false
		}
		t.waits[lock] = true
	}
	return turnLock{}, true
}

func (q *turnQueue) requestsFor(lock turnLock) int {
	waiting := 0
	for _, t := range q.byLock[lock] {
		if t.waits[lock] && t.state != turnWorking && t.request.limited() {
			waiting++
		}
	}
	return waiting
}

func (q *turnQueue) wait(ctx context.Context, t *turn, expired <-chan time.Time) error {
	for {
		q.mu.Lock()
		free := q.mayGo(t)
		q.mu.Unlock()
		if free {
			return nil
		}
		select {
		case <-t.wake:
		case <-ctx.Done():
			return ctx.Err()
		case <-expired:
			return errTurnExpired
		}
	}
}

func (q *turnQueue) busiest(t *turn) turnLock {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, lock := range t.order {
		if q.blocks(t, lock, t.known[lock]) {
			return lock
		}
	}
	for _, lock := range t.order {
		if t.busy[lock] {
			return lock
		}
	}
	return turnLock{}
}

func (q *turnQueue) knownInOrder(t *turn) []turnWant {
	q.mu.Lock()
	defer q.mu.Unlock()
	wants := make([]turnWant, 0, len(t.order))
	for _, lock := range t.order {
		if lock.load == "" {
			wants = append(wants, turnWant{lock: lock, mode: t.known[lock], turnAsk: t.asks[lock]})
		}
	}
	slices.SortStableFunc(wants, func(a, b turnWant) int {
		if a.rank != b.rank || !a.lock.ofOwner() {
			return cmp.Compare(a.rank, b.rank)
		}
		return cmp.Compare(a.lock.name(), b.lock.name())
	})
	return wants
}

type turnAsk struct {
	rank    int
	several bool
}

type turnWant struct {
	turnAsk
	lock turnLock
	mode turnMode
}

func (w turnWant) inOneCallWith(other turnWant) bool {
	return w.turnAsk == other.turnAsk && w.several && w.lock.advisory.Key == other.lock.advisory.Key
}
