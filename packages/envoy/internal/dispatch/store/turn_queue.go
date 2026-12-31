package store

import (
	"cmp"
	"context"
	"maps"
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

// TurnLimits bounds the writers of a process that wait for their turn (Pool.BeginInTurn). Release is
// how long a write waits in all, over each of its transactions, before it holds up no write of
// something free, and Requests is how many requests that have committed nothing wait for one owner.
// Zero is no limit for either. Places is how many writers, for all locks together, wait at a lock in
// Postgres, each with a connection: eight, or one less than the pool has. The others are of a step of
// the server (Pool.InBackground): GiveWay is how long it lets each write go before it, Round is how
// long it waits for several locks before it begins again with fewer, Partial is how long it waits in
// Postgres with some of its locks, and Hold is how long it keeps its locks where it states no time.
type TurnLimits struct {
	Release  time.Duration
	Requests int
	Places   int
	GiveWay  time.Duration
	Round    time.Duration
	Partial  time.Duration
	Hold     time.Duration
}

var defaultTurnLimits = TurnLimits{
	Release: 10 * time.Second, Requests: 32, Places: 8, GiveWay: 5 * time.Second, Round: 10 * time.Second, Partial: 5 * time.Second, Hold: 5 * time.Second,
}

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
	loads  map[turnLock]*turn
	turns  []*turn

	holdsEnded map[[2]string]holdEnds
	metrics    *turnMetrics
}

type turn struct {
	number  uint64
	request *turnRequest
	state   turnState
	wants   map[turnLock]turnMode
	known   map[turnLock]turnMode
	claims  map[turnLock]turnMode
	order   []turnLock
	learned []turnLock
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
	aged    bool
	last    turnLock
	found   map[turnLock]bool
	call    *turnCall
	kept    bool

	gaveBack    uint64
	waitedRound bool
}

func newTurnQueue(limits TurnLimits) *turnQueue {
	return &turnQueue{
		limits: limits, byLock: map[turnLock][]*turn{}, loads: map[turnLock]*turn{},
		holdsEnded: map[[2]string]holdEnds{},
	}
}

func (q *turnQueue) next() uint64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.last++
	return q.last
}

func (q *turnQueue) resume(t *turn, request *turnRequest, load *TurnLoad) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t.kept, t.request, t.writer = false, request, request.writer()
	if !t.aged {
		for _, lock := range t.learned {
			q.enter(t, lock)
			t.known[lock] = t.wants[lock]
		}
	}
	if load != nil {
		q.learnLoad(t, load)
	}
}

func (q *turnQueue) joinCall(step *turn, call *turnCall) {
	number := call.keptNumber(q.next)
	q.mu.Lock()
	defer q.mu.Unlock()
	step.call, step.number = call, number
}

func (t *turn) isBehind(other *turn) bool {
	return other != t && (!other.kept || other.call != t.call)
}

func (q *turnQueue) join(request *turnRequest, load *TurnLoad) *turn {
	number := request.keptNumber(q.next)
	var call *turnCall
	if request != nil {
		call = request.call
	}
	t := &turn{
		number:  number,
		call:    call,
		request: request,
		writer:  request.writer(),
		wants:   map[turnLock]turnMode{},
		known:   map[turnLock]turnMode{},
		claims:  map[turnLock]turnMode{},
		asks:    map[turnLock]turnAsk{},
		waits:   map[turnLock]bool{},
		found:   map[turnLock]bool{},
		wake:    make(chan struct{}, 1),
	}
	if load != nil {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.learnLoad(t, load)
	}
	return t
}

func (q *turnQueue) noteFound(t *turn, busy ...turnLock) {
	q.mu.Lock()
	defer q.mu.Unlock()
	clear(t.found)
	if len(busy) > 0 {
		t.last = busy[0]
	}
	for _, lock := range busy {
		t.found[lock] = true
	}
}

func (q *turnQueue) noteGotAllLocks(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	found := len(t.found)
	maps.DeleteFunc(t.found, func(lock turnLock, _ bool) bool { return !lock.rows })
	if len(t.found) < found {
		q.wakeAll()
	}
}

func (q *turnQueue) learn(t *turn, lock turnLock, mode turnMode, ask turnAsk) {
	if len(t.learned) == 0 {
		q.turns = append(q.turns, t)
	}
	if t.wants[lock] == 0 {
		t.learned = append(t.learned, lock)
		t.asks[lock] = ask
	}
	t.wants[lock] = max(t.wants[lock], mode)
	q.enter(t, lock)
	if !t.aged {
		t.known[lock] = t.wants[lock]
	}
}

func (q *turnQueue) enter(t *turn, lock turnLock) {
	if !slices.Contains(t.order, lock) {
		t.order = append(t.order, lock)
		q.byLock[lock] = append(q.byLock[lock], t)
	}
}

func (q *turnQueue) leave(t *turn, locks []turnLock) {
	for _, lock := range locks {
		delete(t.known, lock)
		delete(t.claims, lock)
		delete(t.waits, lock)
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

func (q *turnQueue) keepOnly(t *turn, busy turnLock) {
	order := t.order
	t.order = nil
	q.leave(t, slices.DeleteFunc(slices.Clone(order), func(lock turnLock) bool { return lock == busy }))
	if slices.Contains(order, busy) {
		t.order = []turnLock{busy}
	}
	if mode := t.wants[busy]; mode != 0 {
		q.enter(t, busy)
		t.known[busy] = mode
		if !busy.ofOwner() {
			t.known[busy] = turnShared
		}
	}
	q.wakeAll()
}

func (q *turnQueue) age(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if t.aged || t.ended || t.state == turnWorking {
		return
	}
	t.aged = true
	if t.state == turnWaiting && !t.kept {
		q.keepOnly(t, q.busyNow(t))
	}
}

func (q *turnQueue) hasAged(t *turn) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return t.aged
}

func (q *turnQueue) standAside(t *turn, busy turnLock) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t.state, t.kept = turnWaiting, true
	clear(t.claims)
	if !busy.ofOwner() {
		busy = turnLock{}
	}
	q.keepOnly(t, busy)
}

func (q *turnQueue) claim(t *turn, locks []turnLock, mode turnMode, listed bool, reached int) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	ask := turnAsk{rank: reached + 1, listed: listed}
	if rank := locks[0].rank(); rank != 0 {
		ask.rank = rank
		for _, lock := range locks[1:] {
			ask.rank = min(ask.rank, lock.rank())
		}
	}
	for _, lock := range locks {
		q.learn(t, lock, mode, ask)
	}
	asked := slices.DeleteFunc(slices.Clone(locks), func(lock turnLock) bool { return t.claims[lock] == t.wants[lock] })
	if !q.free(t, asked) {
		clear(t.found)
		return false
	}
	for _, lock := range locks {
		t.claims[lock] = t.wants[lock]
	}
	return true
}

func (q *turnQueue) toClaim(t *turn, inLine bool) []turnLock {
	if inLine {
		return t.order
	}
	locks := make([]turnLock, 0, len(t.wants))
	for _, want := range q.inOrder(t, t.wants) {
		locks = append(locks, want.lock)
	}
	return locks
}

func (q *turnQueue) mayClaim(t *turn, inLine bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.free(t, q.toClaim(t, inLine)) && (!inLine || q.hasPlace(t))
}

func (q *turnQueue) free(t *turn, locks []turnLock) bool {
	if !slices.ContainsFunc(locks, func(lock turnLock) bool { return slices.ContainsFunc(q.byLock[lock], t.isBehind) }) {
		return true
	}
	order := q.order()
	for _, lock := range locks {
		if order.stopsAt(t, lock) {
			t.last = lock
			return false
		}
	}
	return true
}

func (q *turnQueue) hasPlace(t *turn) bool { return t.outside || q.places < q.limits.Places }

func (q *turnQueue) claimKnown(t *turn, inLine bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	locks := q.toClaim(t, inLine)
	if !q.free(t, locks) || inLine && !q.hasPlace(t) {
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
	for _, lock := range locks {
		q.enter(t, lock)
		t.claims[lock] = t.wants[lock]
		if !t.aged {
			t.known[lock] = t.wants[lock]
		}
	}
	if inLine {
		q.wakeAll()
	}
	return true
}

func (q *turnQueue) giveBack(t *turn) (gave bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.leavePlace(t)
	if t.step && t.state != turnWaiting {
		q.last++
		t.gaveBack = q.last
	}
	if gave = t.step && len(t.claims) > 0; gave {
		t.waitedRound = false
	}
	t.state = turnWaiting
	clear(t.claims)
	if t.aged {
		q.keepOnly(t, t.last)
	} else {
		q.wakeAll()
	}
	return gave
}

func (q *turnQueue) endRound(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t.waitedRound = true
	q.wakeAll()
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
	q.wakeAll()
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
	q.noteKept(t)
	t.state = turnWorking
	order := t.order
	t.order = nil
	q.turns = slices.DeleteFunc(q.turns, func(other *turn) bool { return other == t })
	q.leave(t, order)
	q.wakeAll()
}

func (q *turnQueue) noteKept(t *turn) {
	if !t.granted.IsZero() {
		q.metrics.kept(t.writer, time.Since(t.granted))
		t.granted = time.Time{}
	}
}

func (q *turnQueue) wakeAll() {
	var order *turnOrder
	for _, t := range q.turns {
		if t.state != turnWaiting {
			continue
		}
		if order == nil {
			order = q.order()
		}
		if order.mayGo(t) {
			select {
			case t.wake <- struct{}{}:
			default:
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
		free := q.order().mayGo(t)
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

func (q *turnQueue) mayStand(t *turn, elsewhere turnLock) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	letsPass := t.aged && !elsewhere.ofOwner() && t.wants[elsewhere] == turnExclusive
	return !elsewhere.rows && !elsewhere.advisory.OnlyTried && !letsPass && q.order().mayGo(t) && q.hasPlace(t)
}

func (q *turnQueue) busiest(t *turn) turnLock {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.busyNow(t)
}

func (q *turnQueue) busyNow(t *turn) turnLock {
	order := q.order()
	for _, busy := range []func(turnLock) bool{
		func(lock turnLock) bool { return t.found[lock] },
		func(lock turnLock) bool { return order.stopsAt(t, lock) },
	} {
		if at := slices.IndexFunc(t.order, busy); at >= 0 {
			return t.order[at]
		}
	}
	return t.last
}

func (q *turnQueue) claimedInOrder(t *turn) []turnWant {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.DeleteFunc(q.inOrder(t, t.claims), func(want turnWant) bool { return want.lock.load != "" })
}

func (q *turnQueue) inOrder(t *turn, modes map[turnLock]turnMode) []turnWant {
	wants := make([]turnWant, 0, len(modes))
	firsts, places := map[turnWant]int{}, map[turnLock]int{}
	for place, lock := range t.learned {
		mode := modes[lock]
		if mode == 0 {
			continue
		}
		want := turnWant{lock: lock, mode: mode, turnAsk: t.asks[lock]}
		wants = append(wants, want)
		if places[lock] = place; want.listed {
			kind := turnWant{turnAsk: want.turnAsk, lock: turnLock{advisory: AdvisoryLock{Key: lock.advisory.Key}}}
			if _, asked := firsts[kind]; !asked {
				firsts[kind] = place
			}
			places[lock] = firsts[kind]
		}
	}
	slices.SortStableFunc(wants, func(a, b turnWant) int {
		if order := cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(places[a.lock], places[b.lock])); order != 0 || !a.lock.ofOwner() {
			return order
		}
		return cmp.Compare(a.lock.name(), b.lock.name())
	})
	return wants
}

type turnAsk struct {
	rank   int
	listed bool
}

type turnWant struct {
	turnAsk
	lock turnLock
	mode turnMode
}

func (w turnWant) inOneCallWith(other turnWant) bool {
	return w.turnAsk == other.turnAsk && w.listed && w.lock.advisory.Key == other.lock.advisory.Key
}
