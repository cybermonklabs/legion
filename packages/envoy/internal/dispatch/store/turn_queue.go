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
// write, and Requests is how many requests wait for one owner. Release is how long a write waits in
// all before it holds up no write of something free (Pool.BeginInTurn). Zero is no limit for each of
// the three. Places is how many writers, for all locks together, wait at a lock in Postgres, each with
// a connection of this pool: eight, or one less than the pool has, and half of a request pool's
// connections. The others are of a step of the server
// (Pool.InBackground): GiveWay is how long it lets each write go before it, Round is how long it waits
// for several locks before it begins again with fewer, Partial is how long it waits in Postgres with
// some of its locks, and Hold is how long it keeps its locks where it states no time.
type TurnLimits struct {
	Wait     time.Duration
	Release  time.Duration
	Requests int
	Places   int
	GiveWay  time.Duration
	Round    time.Duration
	Partial  time.Duration
	Hold     time.Duration
}

var defaultTurnLimits = TurnLimits{
	Release: 10 * time.Second, Places: 8, GiveWay: 5 * time.Second, Round: 10 * time.Second, Partial: 5 * time.Second, Hold: 5 * time.Second,
}

func turnLimitsOf(connections int32) TurnLimits {
	limits := defaultTurnLimits
	limits.Places = max(1, min(limits.Places, int(connections)-1))
	return limits
}

// requestPlaces counts the writers that wait at a lock in Postgres with a connection of one request pool.
type requestPlaces struct{ most, taken int }

func requestPlacesOf(connections int32) *requestPlaces {
	return &requestPlaces{most: max(1, int(connections)/2)}
}

type turnQueue struct {
	mu         sync.Mutex
	limits     TurnLimits
	last       uint64
	places     int
	onRequests int
	byLock     map[turnLock][]*turn
	loads      map[turnLock]*turn
	turns      []*turn

	longestPause time.Duration
	holdsEnded   map[[2]string]holdEnds
	metrics      *turnMetrics
}

type turn struct {
	number   uint64
	request  *turnRequest
	state    turnState
	known    map[turnLock]turnMode
	claims   map[turnLock]turnMode
	order    []turnLock
	asks     map[turnLock]turnAsk
	waits    map[turnLock]bool
	load     turnLock
	wake     chan struct{}
	writer   string
	granted  time.Time
	holds    int
	ended    bool
	outside  bool
	placed   bool
	requests *requestPlaces
	step     bool
	kept     bool
	found    []turnLock
	stands   turnLock

	aged     bool
	released map[turnLock]turnMode
	created  turnLock

	gaveBack    uint64
	waitedRound bool

	wantsPlace bool
	pause      time.Duration
}

func newTurnQueue(limits TurnLimits) *turnQueue {
	return &turnQueue{
		limits: limits, byLock: map[turnLock][]*turn{}, loads: map[turnLock]*turn{},
		holdsEnded: map[[2]string]holdEnds{}, longestPause: longestPlacePause,
	}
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

func (q *turnQueue) standsOn(t *turn, requests *requestPlaces) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t.requests = requests
}

func (q *turnQueue) freePlaces(t *turn) int {
	if t.requests != nil {
		return t.requests.most - t.requests.taken
	}
	return q.limits.Places - q.places
}

func (q *turnQueue) countPlace(t *turn, change int) {
	if t.requests != nil {
		t.requests.taken += change
		q.onRequests += change
	} else {
		q.places += change
	}
	q.metrics.placesInUse(q.places + q.onRequests)
}

func (q *turnQueue) noteFound(t *turn, busy ...turnLock) {
	q.mu.Lock()
	defer q.mu.Unlock()
	t.found = slices.Clone(busy)
}

func (q *turnQueue) noteStandsAt(t *turn, wants []turnWant) {
	q.mu.Lock()
	defer q.mu.Unlock()
	stood := t.stands
	t.stands = turnLock{}
	if at := slices.IndexFunc(t.found, func(lock turnLock) bool {
		return slices.ContainsFunc(wants, func(want turnWant) bool { return want.lock == lock })
	}); at >= 0 {
		t.stands = t.found[at]
	}
	if t.stands != stood {
		q.wakeAll()
	}
}

func (q *turnQueue) noteGotAllLocks(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	found := len(t.found)
	t.found, t.stands = slices.DeleteFunc(t.found, func(lock turnLock) bool { return !lock.rows }), turnLock{}
	if len(t.found) < found {
		q.wakeAll()
	}
}

func (q *turnQueue) learn(t *turn, lock turnLock, mode turnMode, ask turnAsk) {
	if len(t.order) == 0 {
		q.turns = append(q.turns, t)
	}
	if t.known[lock] == 0 {
		t.order = append(t.order, lock)
		t.asks[lock] = ask
		q.byLock[lock] = append(q.byLock[lock], t)
	}
	t.known[lock] = max(t.known[lock], mode)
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
	if slices.ContainsFunc(locks, func(lock turnLock) bool { return len(q.byLock[lock]) > 1 }) {
		order := q.order()
		if slices.ContainsFunc(locks, func(lock turnLock) bool { return t.claims[lock] < t.known[lock] && order.stopsAt(t, lock) }) {
			t.found = nil
			return false
		}
	}
	for _, lock := range locks {
		t.claims[lock] = t.known[lock]
	}
	return true
}

func (q *turnQueue) mayGo(t *turn, inLine bool) bool {
	return (len(t.known) == 0 || q.order().mayGo(t)) && (!inLine || t.outside || q.freePlaces(t) > 0)
}

func (q *turnQueue) mayTry(t *turn, inLine bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.mayGo(t, inLine)
}

func (q *turnQueue) claimKnown(t *turn, inLine bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if !q.mayGo(t, inLine) {
		return false
	}
	t.state = turnTrying
	if inLine {
		t.state, t.placed, t.stands = turnInLine, !t.outside, turnLock{}
		if len(t.found) > 0 {
			t.stands = t.found[0]
		}
		t.leavesPause()
	}
	if t.placed {
		q.countPlace(t, 1)
	}
	for lock, mode := range t.known {
		t.claims[lock] = mode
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
	if t.state != turnWaiting && (t.step || t.foundBusy(turnLock{rows: true})) {
		q.last++
		t.gaveBack = q.last
	}
	if gave = t.step && len(t.claims) > 0; gave {
		t.waitedRound = false
	}
	t.state = turnWaiting
	clear(t.claims)
	q.forgetNew(t)
	if t.aged {
		q.keepBusyAlone(t)
	}
	q.wakeAll()
	return gave
}

func (q *turnQueue) age(t *turn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if t.aged || t.ended {
		return
	}
	t.aged, t.released = true, map[turnLock]turnMode{}
	if t.state == turnWaiting {
		q.keepBusyAlone(t)
		q.wakeAll()
	}
}

func (q *turnQueue) keepBusyAlone(t *turn) {
	busy := q.busyNow(t)
	if busy == (turnLock{}) && !t.foundBusy(turnLock{rows: true}) && len(t.order) > 0 {
		busy = t.order[0]
	}
	left := t.besides(busy)
	for _, lock := range left {
		t.released[lock] = max(t.released[lock], t.known[lock])
	}
	t.order = slices.DeleteFunc(t.order, func(lock turnLock) bool { return !lock.isOf(busy) })
	q.leave(t, left)
	if len(t.order) == 0 {
		q.turns = slices.DeleteFunc(q.turns, func(other *turn) bool { return other == t })
	}
}

func (t *turn) besides(busy turnLock) []turnLock {
	return slices.DeleteFunc(slices.Clone(t.order), func(lock turnLock) bool { return lock.isOf(busy) })
}

func (l turnLock) isOf(busy turnLock) bool {
	return l == busy || l.owner != (Owner{}) && l.owner == busy.owner
}

func (t *turn) needsAloneWhatOthersShare(lock turnLock) bool {
	return lock.owner == (Owner{}) && !lock.advisory.Last && t.known[lock] == turnExclusive
}

func (t *turn) yieldsAt(lock turnLock) bool { return t.aged && t.needsAloneWhatOthersShare(lock) }

func (t *turn) stopsOthersAs(lock turnLock) turnMode {
	if t.yieldsAt(lock) {
		return turnShared
	}
	return t.known[lock]
}

func (q *turnQueue) hasToRelease(t *turn) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return t.needsAloneWhatOthersShare(t.order[0]) || len(t.besides(t.order[0])) > 0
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
		q.countPlace(t, -1)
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
	t.leavesPause()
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
	t.leavesPause()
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
	q.leavePlace(t)
	q.noteWork(t)
	t.state, t.kept = turnWaiting, true
	t.leavesPause()
	clear(t.claims)
	clear(t.waits)
	t.found, t.stands = nil, turnLock{}
	q.wakeAll()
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
	t.state = turnWorking
	order := t.order
	t.order = nil
	q.turns = slices.DeleteFunc(q.turns, func(other *turn) bool { return other == t })
	q.leave(t, order)
	q.wakeAll()
}

func (q *turnQueue) leave(t *turn, locks []turnLock) {
	q.noteWork(t)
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

func (q *turnQueue) busiest(t *turn) turnLock {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.busyNow(t)
}

func (q *turnQueue) busyNow(t *turn) turnLock {
	order := q.order()
	for _, busy := range []func(turnLock) bool{
		t.foundBusy,
		func(lock turnLock) bool { return slices.Contains(order.waits[t].locks, lock) && order.stopsAt(t, lock) },
		func(lock turnLock) bool { return order.stopsAt(t, lock) },
	} {
		if at := slices.IndexFunc(t.order, busy); at >= 0 {
			return t.order[at]
		}
	}
	return turnLock{}
}

func (q *turnQueue) knownInOrder(t *turn) []turnWant {
	q.mu.Lock()
	defer q.mu.Unlock()
	wants := make([]turnWant, 0, len(t.order))
	firsts, places := map[turnWant]int{}, map[turnLock]int{}
	for place, lock := range t.order {
		if lock.load != "" {
			continue
		}
		want := turnWant{lock: lock, mode: t.known[lock], turnAsk: t.asks[lock]}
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
