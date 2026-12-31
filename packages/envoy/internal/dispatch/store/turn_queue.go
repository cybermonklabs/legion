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
// long one request waits in all, over each of its transactions, before its first commit that holds a
// write, and Requests is how many requests wait for one owner. Zero is no limit for either. Places is
// how many writers, for all locks together, wait at a lock in Postgres, each with a connection: eight,
// or one less than the pool has.
type TurnLimits struct {
	Wait     time.Duration
	Requests int
	Places   int
}

var defaultTurnLimits = TurnLimits{Places: 8}

func turnLimitsOf(connections int32) TurnLimits {
	limits := defaultTurnLimits
	limits.Places = max(1, min(limits.Places, int(connections)-1))
	return limits
}

type turnQueue struct {
	mu     sync.Mutex
	limits TurnLimits
	last   uint64
	places int
	byLock map[turnLock][]*turn
	loads  map[turnLock]bool

	metrics *turnMetrics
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
}

func newTurnQueue(limits TurnLimits) *turnQueue {
	return &turnQueue{limits: limits, byLock: map[turnLock][]*turn{}, loads: map[turnLock]bool{}}
}

func (q *turnQueue) join(request *turnRequest, kept uint64, load *TurnLoad) *turn {
	q.mu.Lock()
	defer q.mu.Unlock()
	if kept == 0 {
		kept = request.keptNumber(func() uint64 { q.last++; return q.last })
	}
	t := &turn{
		number:  kept,
		request: request,
		writer:  request.writer(),
		known:   map[turnLock]turnMode{},
		claims:  map[turnLock]turnMode{},
		asks:    map[turnLock]turnAsk{},
		waits:   map[turnLock]bool{},
		wake:    make(chan struct{}, 1),
	}
	if load != nil {
		q.learnLoad(t, load)
	}
	return t
}

func (q *turnQueue) blocks(t *turn, lock turnLock, mode turnMode) bool {
	for _, other := range q.byLock[lock] {
		if other == t {
			continue
		}
		claimed := other.claims[lock]
		if claimed.conflicts(mode) || claimed != 0 && other.state == turnInLine {
			return true
		}
		if other.state != turnWorking && other.number < t.number && other.known[lock].conflicts(mode) && !q.standsAside(other, lock) {
			return true
		}
	}
	return false
}

func (q *turnQueue) mayGo(t *turn) bool {
	if t.load != (turnLock{}) && q.blocks(t, t.load, turnExclusive) {
		return false
	}
	for lock, mode := range t.known {
		if q.blocks(t, lock, mode) {
			return false
		}
	}
	return true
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
	ask := turnAsk{rank: reached + 1}
	if locks[0].ofOwner() {
		ask = turnAsk{rank: turnRanks[locks[0].owner.Kind], several: true}
		for _, lock := range locks[1:] {
			ask.rank = min(ask.rank, turnRanks[lock.owner.Kind])
		}
	}
	free := true
	for _, lock := range locks {
		q.learn(t, lock, mode, ask)
		free = free && !q.blocks(t, lock, t.known[lock])
	}
	if !free {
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
	if !q.mayGo(t) || inLine && q.places >= q.limits.Places {
		return false
	}
	t.state = turnTrying
	if inLine {
		t.state = turnInLine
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
	switch t.state {
	case turnInLine:
		q.places--
		q.metrics.placesInUse(q.places)
	case turnLoading:
		delete(q.loads, t.load)
	case turnTrying, turnWaiting, turnWorking:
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

// keepPlace takes the claims from a turn that has not ended and leaves it in line, so that a writer
// that came later still waits for it. It counts as no waiting request.
func (q *turnQueue) keepPlace(t *turn) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if t.ended {
		return false
	}
	q.noteWork(t)
	t.state = turnWaiting
	clear(t.claims)
	clear(t.waits)
	q.wakeOn(t.order)
	return true
}

func (q *turnQueue) noteWork(t *turn) {
	if !t.granted.IsZero() {
		q.metrics.kept(t.writer, time.Since(t.granted))
		t.granted = time.Time{}
	}
}

func (q *turnQueue) leaveEnded(t *turn) {
	if !t.ended || t.holds > 0 {
		return
	}
	q.leavePlace(t)
	q.noteWork(t)
	t.state = turnWorking
	order := t.order
	t.order = nil
	for _, lock := range order {
		left := slices.DeleteFunc(q.byLock[lock], func(other *turn) bool { return other == t })
		if len(left) == 0 {
			delete(q.byLock, lock)
		} else {
			q.byLock[lock] = left
		}
	}
	q.wakeOn(order)
}

func (q *turnQueue) wakeOn(locks []turnLock) {
	for _, lock := range locks {
		for _, other := range q.byLock[lock] {
			if other.state == turnWaiting && q.mayGo(other) {
				select {
				case other.wake <- struct{}{}:
				default:
				}
			}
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
	return turnLock{}
}

func (q *turnQueue) knownInOrder(t *turn) []turnWant {
	q.mu.Lock()
	defer q.mu.Unlock()
	wants := make([]turnWant, 0, len(t.order))
	for _, lock := range t.order {
		if lock != t.load {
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
	return w.turnAsk == other.turnAsk && w.several
}
