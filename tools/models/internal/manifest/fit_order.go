package manifest

import (
	"encoding/binary"
	"slices"
	"time"
)

// An orderPlan separates the manifest's command and dependency inventory from the order in which
// equal-time requests reach the slot queue. A node is a command, a zero-time prerequisite, or
// the acquisition/release of a worker in one of the runner's pools.
type orderPlan struct {
	nodes []orderNode
	pools []orderPool
	after []int
}

type orderPool struct {
	width int
	tasks []int
}

type orderKind uint8

const (
	orderGate orderKind = iota
	orderCommand
	orderTakeWorker
	orderDropWorker
)

type orderNode struct {
	kind      orderKind
	deps      []int
	any       []int // A shared transpile starts when its first worker reaches it.
	pool      int
	previous  int // Previous task submitted behind the same readiness gate, or -1.
	used      int
	java      bool
	heap      float64
	resident  bool // The shared transpiler stays resident after its first grant.
	inductive bool // Inductive checks use their own serial lane.
	forTime   time.Duration
}

func (p *orderPlan) newNode(n orderNode) int {
	p.nodes = append(p.nodes, n)
	return len(p.nodes) - 1
}

func (p *orderPlan) add(n orderNode) int {
	n.deps = p.after
	return p.newNode(n)
}

func (p *orderPlan) then(deps []int, f func()) {
	previous := p.after
	p.after = deps
	f()
	p.after = previous
}

func (p *orderPlan) command(slots, used int, java bool, heap float64, bound time.Duration, done func()) {
	id := p.add(orderNode{kind: orderCommand, used: min(max(1, used), slots), java: java, heap: heap, forTime: bound})
	p.then([]int{id}, done)
}

func (p *orderPlan) earlierWorker(s *orderState, id int) bool {
	before := p.nodes[id].previous
	return before >= 0 && s.status[before] == orderPending
}

func (p *orderPlan) makePool(width int) *pool {
	id := len(p.pools)
	p.pools = append(p.pools, orderPool{width: width})
	return &pool{plan: p, id: id}
}

func (p *orderPlan) poolTask(id int, task func(func())) {
	previous := -1
	for _, candidate := range slices.Backward(p.pools[id].tasks) {
		if slices.Equal(p.nodes[candidate].deps, p.after) {
			previous = candidate
			break
		}
	}
	take := p.add(orderNode{kind: orderTakeWorker, pool: id, previous: previous})
	p.pools[id].tasks = append(p.pools[id].tasks, take)
	p.then([]int{take}, func() {
		task(func() { p.add(orderNode{kind: orderDropWorker, pool: id}) })
	})
}

func (p *orderPlan) join(deps []int) []int {
	if len(deps) <= 1 {
		return deps
	}
	slices.Sort(deps)
	return []int{p.newNode(orderNode{deps: slices.Compact(deps)})}
}

const (
	orderPending byte = iota
	orderQueued
	orderRunning
	orderDone
)

type orderActive struct {
	id   int
	left time.Duration
}

type orderState struct {
	status         []byte
	active         []orderActive
	queue          []int
	workers        []int
	finished, used int
	java           bool
	remaining      time.Duration
	peakSlots      int
}

func (s orderState) fork(dst orderState) orderState {
	s.status = append(dst.status[:0], s.status...)
	s.active = append(dst.active[:0], s.active...)
	s.queue = append(dst.queue[:0], s.queue...)
	s.workers = append(dst.workers[:0], s.workers...)
	return s
}

func (s orderState) key() string {
	var buffer [256]byte
	b := buffer[:0]
	for i, state := range s.status {
		if i%4 == 0 {
			b = append(b, state)
		} else {
			b[len(b)-1] |= state << (2 * (i % 4))
		}
	}
	b = binary.AppendUvarint(b, uint64(len(s.active)))
	for _, cmd := range s.active {
		b = binary.AppendUvarint(b, uint64(cmd.id))
		b = binary.AppendUvarint(b, uint64(cmd.left))
	}
	for _, id := range s.queue {
		b = binary.AppendUvarint(b, uint64(id))
	}
	return string(b)
}

func (p *orderPlan) finish(s *orderState, id int) {
	s.status[id] = orderDone
	s.finished++
}

func (p *orderPlan) ready(s *orderState, n orderNode) bool {
	for _, id := range n.deps {
		if s.status[id] != orderDone {
			return false
		}
	}
	for _, id := range n.any {
		if s.status[id] == orderDone {
			return true
		}
	}
	return len(n.any) == 0
}

// SlotDecision is how the first-in, first-out queue examines one waiting command.
type SlotDecision uint8

const (
	SlotGrant SlotDecision = iota
	SlotSkip
	SlotWait
)

// DecideSlot skips a waiter that cannot share the Java permit. A compatible
// waiter that needs more free slots stops the scan even if a smaller one follows.
func DecideSlot(free, needed int, javaBusy, needsJava bool) SlotDecision {
	if javaBusy && needsJava {
		return SlotSkip
	}
	if free < needed {
		return SlotWait
	}
	return SlotGrant
}

// grant matches runner/slots.go: skip an exclusive Java waiter while Java is busy, but
// do not bypass the first compatible waiter that needs more free slots.
func (p *orderPlan) grant(s *orderState, jobs int) {
	granted := false
scan:
	for i := 0; i < len(s.queue); {
		id := s.queue[i]
		n := p.nodes[id]
		switch DecideSlot(jobs-s.used, n.used, s.java, n.java) {
		case SlotSkip:
			i++
			continue
		case SlotWait:
			break scan
		}
		s.queue = slices.Delete(s.queue, i, i+1)
		granted = true
		s.active = append(s.active, orderActive{id, n.forTime})
		s.status[id] = orderRunning
		s.used += n.used
		s.java = s.java || n.java
	}
	if granted {
		s.peakSlots = max(s.peakSlots, s.used)
		slices.SortFunc(s.active, func(a, b orderActive) int { return a.id - b.id })
	}
}

func (p *orderPlan) complete(s *orderState, i int, jobs int) {
	id := s.active[i].id
	n := p.nodes[id]
	s.active = slices.Delete(s.active, i, i+1)
	s.used -= n.used
	if n.java {
		s.java = false
	}
	p.finish(s, id)
	p.grant(s, jobs)
}

func (p *orderPlan) normalize(s *orderState, jobs int, isolated bool) {
	for {
		before := s.finished
		// FIFO lets us commute releases ahead of new requests at the same clock tick,
		// except that an exclusive Java holder can change which waiter may skip the head.
		for {
			if isolated && slices.ContainsFunc(s.active, func(a orderActive) bool { return a.left == 0 && p.nodes[a.id].java }) {
				break
			}
			i := slices.IndexFunc(s.active, func(a orderActive) bool { return a.left == 0 })
			if i < 0 {
				break
			}
			p.complete(s, i, jobs)
		}
		for id, n := range p.nodes {
			if s.status[id] != orderPending || (n.kind != orderGate && n.kind != orderDropWorker) || !p.ready(s, n) {
				continue
			}
			if n.kind == orderDropWorker {
				s.workers[n.pool]--
			}
			p.finish(s, id)
		}
		if before == s.finished {
			return
		}
	}
}

// Without another completion due at this instant, unopposed worker admissions commute
// with CPU requests. Execute them once instead of visiting every shuffle of the same actions.
func (p *orderPlan) admitUnopposed(s *orderState) bool {
	changed := false
	for pool, group := range p.pools {
		free := group.width - s.workers[pool]
		if free == 0 {
			continue
		}
		first, eligible, ready := -1, 0, 0
		for _, id := range group.tasks {
			if s.status[id] != orderPending || !p.ready(s, p.nodes[id]) {
				continue
			}
			ready++
			if !p.earlierWorker(s, id) {
				first = id
				eligible++
			}
			if ready > free && eligible > 1 {
				break
			}
		}
		if first >= 0 && (ready <= free || eligible == 1) {
			s.workers[pool]++
			p.finish(s, first)
			changed = true
		}
	}
	return changed
}

type orderSearch struct {
	p        *orderPlan
	jobs     int
	isolated bool
	instant  bool
	// A structurally identical state with the same remaining command times has the same future.
	// For maximization, keep only the visit with the largest elapsed time.
	seen      map[string]time.Duration
	best, cap span
	limit     int
	unknown   bool
	children  []orderState
}

func (p *orderPlan) bounds(jobs int, isolated bool) span {
	var result span
	// Pack potential nonresident heaps into the CPU capacity, and charge the shared
	// transpiler once. At most one inductive command runs. With isolation only one
	// Java command can own the permit, so the largest single heap is enough.
	bySlots := make([]float64, jobs+1)
	var resident, inductive float64
	for _, n := range p.nodes {
		result.high += n.forTime
		result.peakSlots = min(jobs, result.peakSlots+n.used)
		switch {
		case isolated:
			result.peakHeap = max(result.peakHeap, n.heap)
		case n.resident:
			resident = max(resident, n.heap)
		case n.inductive:
			inductive = max(inductive, n.heap)
		case n.heap != 0:
			for i := jobs; i >= n.used; i-- {
				bySlots[i] = max(bySlots[i], bySlots[i-n.used]+n.heap)
			}
		}
	}
	if !isolated {
		result.peakHeap = resident + max(bySlots[jobs], inductive+bySlots[jobs-1])
	}
	return result
}

// longest searches the full-cap model, not arbitrary command durations. It
// branches on same-instant events that may change future grants, and only
// advances time when those events are exhausted. The next instant is then
// fixed by the active commands' remaining times. Memoization does not discard
// an outcome: the same queue, prerequisites and timers have the same future,
// and a later visit to that state can only give a later end. Serial time left
// is an upper bound on that future, since every positive advance consumes time
// from at least one active command.
func (p *orderPlan) longest(jobs, limit int, isolated bool) (span, int, bool) {
	search := orderSearch{p: p, jobs: jobs, isolated: isolated, seen: map[string]time.Duration{}, limit: limit}
	search.cap = p.bounds(jobs, isolated)
	search.instant = slices.ContainsFunc(p.nodes, func(n orderNode) bool { return n.kind == orderCommand && n.forTime == 0 })
	search.visit(orderState{status: make([]byte, len(p.nodes)), workers: make([]int, len(p.pools)), remaining: search.cap.high}, 0, 0)
	// Heap occupancy can depend on zero-time handoffs that commute for elapsed time.
	search.best.peakHeap = search.cap.peakHeap
	return search.best, len(search.seen), !search.unknown
}

func (r *orderSearch) child(s orderState, depth int) orderState {
	if depth == len(r.children) {
		r.children = append(r.children, orderState{
			status:  make([]byte, 0, len(s.status)),
			active:  make([]orderActive, 0, r.jobs),
			queue:   make([]int, 0, len(s.status)),
			workers: make([]int, 0, len(s.workers)),
		})
	}
	return s.fork(r.children[depth])
}

func (r *orderSearch) visit(s orderState, elapsed time.Duration, depth int) {
	if r.unknown {
		return
	}
	p := r.p
	for {
		p.normalize(&s, r.jobs, r.isolated)
		r.best.peakSlots = max(r.best.peakSlots, s.peakSlots)
		if !r.instant && !slices.ContainsFunc(s.active, func(a orderActive) bool { return a.left == 0 }) && p.admitUnopposed(&s) {
			continue
		}
		if s.finished == len(p.nodes) {
			r.best.high = max(r.best.high, elapsed)
			return
		}
		if elapsed+s.remaining <= r.best.high && r.best.peakSlots >= r.cap.peakSlots {
			return
		}
		key := s.key()
		if past, ok := r.seen[key]; ok && past >= elapsed {
			return
		}
		if len(r.seen) >= r.limit {
			r.unknown = true
			return
		}
		r.seen[key] = elapsed
		branched := false
		for i, cmd := range s.active {
			if cmd.left != 0 {
				continue
			}
			child := r.child(s, depth)
			p.complete(&child, i, r.jobs)
			r.visit(child, elapsed, depth+1)
			branched = true
		}
		for id, n := range p.nodes {
			if s.status[id] != orderPending || !p.ready(&s, n) {
				continue
			}
			switch n.kind {
			case orderCommand:
				child := r.child(s, depth)
				child.status[id] = orderQueued
				child.queue = append(child.queue, id)
				p.grant(&child, r.jobs)
				r.visit(child, elapsed, depth+1)
				branched = true
			case orderTakeWorker:
				if s.workers[n.pool] >= p.pools[n.pool].width || p.earlierWorker(&s, id) {
					continue
				}
				child := r.child(s, depth)
				child.workers[n.pool]++
				p.finish(&child, id)
				r.visit(child, elapsed, depth+1)
				branched = true
			}
		}
		if branched {
			return
		}
		if len(s.active) == 0 {
			r.unknown = true // A blocked plan does not prove a finite bound.
			return
		}
		advance := s.active[0].left
		for _, a := range s.active[1:] {
			advance = min(advance, a.left)
		}
		for i := range s.active {
			s.active[i].left -= advance
		}
		s.remaining -= advance * time.Duration(len(s.active))
		elapsed += advance
	}
}
