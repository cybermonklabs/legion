package held

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/intake/delivery"
)

// exactTime uses the signed seconds since year 1 that time's gob stores, plus
// nanoseconds. UnixNano wraps outside 1678..2262. Moving Unix's epoch back to
// year 1 also avoids losing the earliest representable times to Unix overflow.
// Signed additions intentionally invert time.Unix's modulo-64-bit epoch shift
// (Go 1.27 time.go:unixSec/unixTime); no saturation or calendar reconstruction
// is involved. Locations and monotonic readings do not order durable due times.
type exactTime struct {
	secHi int32
	secLo uint32
	nanos uint32
}

const unixEpochSeconds int64 = (1969*365 + 1969/4 - 1969/100 + 1969/400) * 24 * 60 * 60

func exact(t time.Time) exactTime {
	seconds := t.Unix() + unixEpochSeconds
	return exactTime{secHi: int32(seconds >> 32), secLo: uint32(seconds), nanos: uint32(t.Nanosecond())}
}
func (a exactTime) before(b exactTime) bool {
	return a.secHi < b.secHi || a.secHi == b.secHi && (a.secLo < b.secLo || a.secLo == b.secLo && a.nanos < b.nanos)
}
func (a exactTime) time() time.Time {
	seconds := int64(a.secHi)<<32 | int64(a.secLo)
	return time.Unix(seconds-unixEpochSeconds, int64(a.nanos)).UTC()
}

type identity struct {
	token [16]byte
	route uint8
	body  bool
}

func routeNumber(route delivery.Route) uint8 {
	switch route {
	case delivery.GitHub:
		return 1
	case delivery.Slack:
		return 2
	default:
		return 0
	}
}
func routeName(route uint8) delivery.Route {
	if route == 1 {
		return delivery.GitHub
	}
	return delivery.Slack
}
func identify(key string) (identity, bool) {
	route, token, ok := strings.Cut(key, ".")
	id := identity{route: routeNumber(delivery.Route(route))}
	if !ok || !delivery.ValidToken(delivery.Route(route), token) {
		return identity{}, false
	}
	if strings.HasPrefix(token, "body") {
		id.body = true
		token = token[4:]
	}
	for i := range len(token) / 2 {
		id.token[i] = tokenNibble(token[2*i])<<4 | tokenNibble(token[2*i+1])
	}
	return id, true
}

// The shared grammar has already checked each nibble.
func tokenNibble(c byte) byte {
	if c <= '9' {
		return c - '0'
	}
	return c - 'a' + 10
}
func (id identity) encodeToken(out *[32]byte) {
	if id.body {
		copy(out[:4], "body")
		hex.Encode(out[4:], id.token[:14])
	} else {
		hex.Encode(out[:], id.token[:])
	}
}
func (id identity) key() string {
	var token [32]byte
	id.encodeToken(&token)
	return string(routeName(id.route)) + "." + string(token[:])
}
func (a identity) less(b identity) bool {
	if a.route != b.route {
		return a.route < b.route
	}
	if a.body == b.body {
		return bytes.Compare(a.token[:], b.token[:]) < 0
	}
	var at, bt [32]byte
	a.encodeToken(&at)
	b.encodeToken(&bt)
	return bytes.Compare(at[:], bt[:]) < 0
}
func (id identity) shard() int   { return (int(id.route)-1)*256 + int(id.token[0]) }
func (id identity) hash() uint64 { return binary.LittleEndian.Uint64(id.token[8:]) }

const indexShards = 2 * 256
const (
	queued uint8 = iota
	claimed
	started
)

// No entry pointer escapes Store.mu: erase can move the route's last entry.
// Fixed claims survive a failed scan independently of this storage.
type indexEntry struct {
	revision uint64
	due      exactTime
	seen     uint32
	position uint32
	id       identity
	reason   uint8
	state    uint8
}

type entrySlab [512]indexEntry

type indexShard struct {
	slots []uint32
	live  int
}
type handle = uint32

func slabHandle(route uint8, slot int) handle { return uint32(route)<<31 | uint32(slot+1) }

type heldIndex struct {
	shards      [indexShards]indexShard
	slabs       [2][]*entrySlab
	heaps       [2][]uint32
	liveByRoute [2]int
	live        int
	counts      [2][len(reasonNames)]int64
}

func (x *heldIndex) entry(h handle) *indexEntry {
	route, slot := h>>31, int(h&0x7fffffff)-1
	return &x.slabs[route][slot/512][slot%512]
}
func (x *heldIndex) findSlot(id identity) (int, bool) {
	s := &x.shards[id.shard()]
	if len(s.slots) == 0 {
		return 0, false
	}
	mask := len(s.slots) - 1
	for slot := int(id.hash() & uint64(mask)); ; slot = (slot + 1) & mask {
		h := s.slots[slot]
		if h == 0 {
			return slot, false
		}
		if x.entry(h).id == id {
			return slot, true
		}
	}
}
func (x *heldIndex) find(id identity) (handle, bool) {
	slot, exists := x.findSlot(id)
	if !exists {
		return 0, false
	}
	return x.shards[id.shard()].slots[slot], true
}

func (x *heldIndex) resize(shard, capacity int) {
	s := &x.shards[shard]
	old := s.slots
	if capacity == 0 {
		s.slots = nil
		return
	}
	s.slots = make([]uint32, capacity)
	for _, h := range old {
		if h == 0 {
			continue
		}
		slot, _ := x.findSlot(x.entry(h).id)
		s.slots[slot] = h
	}
}

// put reports a metadata change. A KV revision is immutable: an unchanged or
// older read only stamps reconciliation, with no heap fix, count churn or wake.
func (x *heldIndex) put(e indexEntry) bool {
	h, exists := x.find(e.id)
	if exists {
		old := x.entry(h)
		if old.revision >= e.revision {
			old.seen = e.seen
			return false
		}
		x.counts[e.id.route-1][old.reason]--
		x.counts[e.id.route-1][e.reason]++
		e.position, e.state = old.position, old.state
		*old = e
		if e.position != 0 {
			x.fix(e.id.route-1, int(e.position-1))
		}
		return true
	}
	s := &x.shards[e.id.shard()]
	if len(s.slots) == 0 {
		x.resize(e.id.shard(), 4)
	} else if (s.live+1)*4 > len(s.slots)*3 {
		x.resize(e.id.shard(), 2*len(s.slots))
	}
	route := e.id.route - 1
	idx := x.liveByRoute[route]
	if idx%512 == 0 {
		slabs := x.slabs[route]
		if len(slabs) == cap(slabs) {
			next := make([]*entrySlab, len(slabs), max(4, 2*cap(slabs)))
			copy(next, slabs)
			slabs = next
		}
		x.slabs[route] = append(slabs, new(entrySlab))
	}
	h = slabHandle(route, idx)
	*x.entry(h) = e
	slot, _ := x.findSlot(e.id)
	s.slots[slot] = h
	x.liveByRoute[route]++
	s.live++
	x.live++
	x.counts[e.id.route-1][e.reason]++
	if e.state == queued {
		x.push(h)
	}
	return true
}

// Backshift leaves no tombstones. The dense slab move repairs only the moved
// entry's hash slot and heap handle, even when its shard differs from id's.
func (x *heldIndex) erase(id identity) bool {
	slot, exists := x.findSlot(id)
	if !exists {
		return false
	}
	s := &x.shards[id.shard()]
	h := s.slots[slot]
	e := x.entry(h)
	route := id.route - 1
	x.counts[route][e.reason]--
	if e.position != 0 {
		x.removeHeap(route, int(e.position-1))
	}
	mask, hole := len(s.slots)-1, slot
	for slot := (hole + 1) & mask; s.slots[slot] != 0; slot = (slot + 1) & mask {
		moved := s.slots[slot]
		home := int(x.entry(moved).id.hash() & uint64(mask))
		if (slot-home)&mask < (slot-hole)&mask {
			continue
		}
		s.slots[hole] = moved
		hole = slot
	}
	s.slots[hole] = 0
	last := slabHandle(route, x.liveByRoute[route]-1)
	tail := x.entry(last)
	if h != last {
		*e = *tail
		slot, _ := x.findSlot(e.id)
		x.shards[e.id.shard()].slots[slot] = h
		if e.position != 0 {
			x.heaps[route][e.position-1] = h
		}
	}
	*tail = indexEntry{}
	s.live--
	x.live--
	x.liveByRoute[route]--
	if x.liveByRoute[route]%512 == 0 {
		slabs := x.slabs[route]
		slabs[len(slabs)-1] = nil
		slabs = slabs[:len(slabs)-1]
		switch {
		case len(slabs) == 0:
			slabs = nil
		case len(slabs)*4 < cap(slabs):
			capacity := 4
			for capacity < len(slabs) {
				capacity *= 2
			}
			next := make([]*entrySlab, len(slabs), capacity)
			copy(next, slabs)
			slabs = next
		}
		x.slabs[route] = slabs
	}
	if s.live == 0 {
		x.resize(id.shard(), 0)
	} else if s.live*4 < len(s.slots) {
		x.resize(id.shard(), max(4, len(s.slots)/2))
	}
	x.shrinkHeap(route)
	return true
}

func (x *heldIndex) less(a, b handle) bool {
	ea, eb := x.entry(a), x.entry(b)
	if ea.due != eb.due {
		return ea.due.before(eb.due)
	}
	return ea.id.less(eb.id)
}
func (x *heldIndex) swap(route uint8, a, b int) {
	q := x.heaps[route]
	q[a], q[b] = q[b], q[a]
	x.entry(q[a]).position, x.entry(q[b]).position = uint32(a+1), uint32(b+1)
}
func (x *heldIndex) up(route uint8, i int) int {
	for i > 0 {
		p := (i - 1) / 2
		if !x.less(x.heaps[route][i], x.heaps[route][p]) {
			break
		}
		x.swap(route, i, p)
		i = p
	}
	return i
}
func (x *heldIndex) down(route uint8, i int) {
	q := x.heaps[route]
	for {
		child := 2*i + 1
		if child >= len(q) {
			return
		}
		if child+1 < len(q) && x.less(q[child+1], q[child]) {
			child++
		}
		if !x.less(q[child], q[i]) {
			return
		}
		x.swap(route, i, child)
		i = child
	}
}
func (x *heldIndex) fix(route uint8, i int) { x.down(route, x.up(route, i)) }
func (x *heldIndex) push(h handle) {
	e := x.entry(h)
	route := e.id.route - 1
	q := x.heaps[route]
	if len(q) == cap(q) {
		next := make([]handle, len(q), max(4, 2*cap(q)))
		copy(next, q)
		q = next
	}
	x.heaps[route] = append(q, h)
	e.position = uint32(len(q) + 1)
	x.up(route, len(q))
}
func (x *heldIndex) removeHeap(route uint8, i int) {
	q := x.heaps[route]
	last := len(q) - 1
	x.swap(route, i, last)
	x.entry(q[last]).position = 0
	q[last] = 0
	x.heaps[route] = q[:last]
	if i < last {
		x.fix(route, i)
	}
}
func (x *heldIndex) shrinkHeap(route uint8) {
	q := x.heaps[route]
	if len(q) == 0 {
		x.heaps[route] = nil
		return
	}
	if len(q)*4 >= cap(q) {
		return
	}
	capacity := 4
	for capacity < len(q) {
		capacity *= 2
	}
	next := make([]handle, len(q), capacity)
	copy(next, q)
	x.heaps[route] = next
}
