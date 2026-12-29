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
	turnInLine
	turnWorking
)

// TurnLimits bounds the writers of a process that wait for their turn (Pool.BeginInTurn). Wait is how
// long one request waits in all, over each of its transactions, before its first commit, and Requests
// is how many requests wait for one owner. Zero is no limit for either. Places is how many writers, for
// all locks together, wait at a lock in Postgres, each with a connection. The others are of a step of
// the server (Pool.InBackground): GiveWay is how long it lets each write go before it, Round is how
// long it waits for several locks before it begins again with fewer, Partial is how long it waits in
// Postgres with some of its locks, and Hold is how long it keeps its locks where it states no time.
type TurnLimits struct {
	Wait     time.Duration
	Requests int
<<<<<<< 29152c0b5e5055220c7cc0e409d4eb6ad31f6da8
	Places   int
}

var defaultTurnLimits = TurnLimits{Places: 8}
=======
	// Places is how many writers, for all locks together, wait at a lock in Postgres, each with a connection.
	Places int
	// GiveWay is how long a step of the server lets each write go before it (Pool.InBackground).
	GiveWay time.Duration
	// Round is how long such a step waits for several locks before it begins again with fewer.
	Round time.Duration
	// Partial is how long it waits in Postgres with some of its locks.
	Partial time.Duration
	// Hold is how long it keeps its locks where it states no time of its own.
	Hold time.Duration
}

var defaultTurnLimits = TurnLimits{
	Wait: 10 * time.Second, Requests: 32, Places: 8,
	GiveWay: 5 * time.Second, Round: 10 * time.Second, Partial: 5 * time.Second, Hold: 5 * time.Second,
}
>>>>>>> 7bf85308172706ccfa9da1656d76f015e5dba97b

type turnQueue struct {
	mu     sync.Mutex
	limits TurnLimits
	last   uint64
	places int
	byLock map[turnLock][]*turn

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
	waits   map[turnLock]bool
	wake    chan struct{}
	writer  string
	granted time.Time
	holds   int
	ended   bool
	outside bool
	placed  bool
}

func newTurnQueue() *turnQueue {
	return &turnQueue{limits: defaultTurnLimits, byLock: map[turnLock][]*turn{}, holdsEnded: map[[2]string]holdEnds{}}
}

func (q *turnQueue) join(request *turnRequest) *turn {
	q.mu.Lock()
	defer q.mu.Unlock()
	return &turn{
		number:  request.keptNumber(func() uint64 { q.last++; return q.last }),
		request: request,
		writer:  request.writer(),
		known:   map[turnLock]turnMode{},
		claims:  map[turnLock]turnMode{},
		waits:   map[turnLock]bool{},
		wake:    make(chan struct{}, 1),
	}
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
		if other.state != turnWorking && other.number < t.number && other.known[lock].conflicts(mode) {
			return true
		}
	}
	return false
}

func (q *turnQueue) mayGo(t *turn) bool {
	for lock, mode := range t.known {
		if q.blocks(t, lock, mode) {
			return false
		}
	}
	return true
}

func (q *turnQueue) learn(t *turn, lock turnLock, mode turnMode) {
	if t.known[lock] == 0 {
		t.order = append(t.order, lock)
		q.byLock[lock] = append(q.byLock[lock], t)
	}
	t.known[lock] = max(t.known[lock], mode)
}

func (q *turnQueue) claim(t *turn, locks []turnLock, mode turnMode) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	free := true
	for _, lock := range locks {
		q.learn(t, lock, mode)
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
	if !t.granted.IsZero() {
		q.metrics.kept(t.writer, time.Since(t.granted))
		t.granted = time.Time{}
	}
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
		if limited && lock.owner != (Owner{}) && q.requestsFor(lock) >= q.limits.Requests {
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
		wants = append(wants, turnWant{lock: lock, mode: t.known[lock]})
	}
	slices.SortStableFunc(wants, func(a, b turnWant) int {
		if a.lock.rank() == 0 && b.lock.rank() == 0 {
			return 0
		}
		return cmp.Or(cmp.Compare(a.lock.rank(), b.lock.rank()), cmp.Compare(a.lock.name(), b.lock.name()))
	})
	return wants
}

type turnWant struct {
	lock turnLock
	mode turnMode
}
