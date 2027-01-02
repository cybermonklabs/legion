package connwait

import (
	"container/list"
	"context"
	"sync"
	"time"
)

// Places puts the requests that have started before the new ones at one pool. A place is one
// connection of the pool that a request has, or that it waits for. A new request, one that has had no
// connection of its own yet, gets one only while fewer than size are taken, and waits in line for it
// otherwise. A request that has started takes its place at once, above size too, so that it never
// stands behind new ones. Work that no request does takes none.
//
// A request that has no connection and waits for none holds no place, whatever it does meanwhile: it
// calls another service, reads a slow body, or keeps a socket open.
type Places struct {
	set      *PlaceSet
	size     int
	taken    int
	expected int
}

// PlaceSet is the places of the pools that one request can need. A new request that needs two of them
// stands in one line until both have room, and each place that comes free goes to the request that has
// waited longest of those that can go on. The zero value is ready.
type PlaceSet struct {
	mu    sync.Mutex
	lines []*line
	came  uint64
}

type line struct {
	own, next *Places
	waiting   list.List
}

type newcomer struct {
	came    uint64
	journey *journey
	turn    chan struct{}
}

// PlaceCounts is the places of one pool: how many are taken, how many new requests wait in line for
// one, and up to how many taken ones a new request gets one.
type PlaceCounts struct {
	Taken, Waiting, Size int
}

// New is the places of a pool of the set that lets a new request in while fewer than size are taken.
func (s *PlaceSet) New(size int) *Places { return &Places{set: s, size: max(size, 1)} }

// NewPlaces is PlaceSet.New for a pool that is alone in its set.
func NewPlaces(size int) *Places { return new(PlaceSet).New(size) }

// Counts is the places as they are now. A request that needs two pools waits at the one that is full.
func (p *Places) Counts() PlaceCounts {
	p.set.mu.Lock()
	defer p.set.mu.Unlock()
	counts := PlaceCounts{Taken: p.taken, Size: p.size}
	for _, l := range p.set.lines {
		if l.fullLocked() == p {
			counts.Waiting += l.waiting.Len()
		}
	}
	return counts
}

// GiveBack gives back the place that Wait.End handed over with a connection.
func (p *Places) GiveBack() {
	p.set.mu.Lock()
	defer p.set.mu.Unlock()
	p.taken--
	p.set.letInLocked()
}

func (p *Places) hasRoomLocked() bool { return p.taken+p.expected < p.size }

func (l *line) fullLocked() *Places {
	switch {
	case !l.own.hasRoomLocked():
		return l.own
	case l.next != nil && !l.next.hasRoomLocked():
		return l.next
	}
	return nil
}

func (l *line) letInLocked(j *journey) {
	l.own.taken++
	if l.next != nil {
		j.setOffLocked()
	}
}

func (s *PlaceSet) letInLocked() {
	for {
		var longest *line
		var first *newcomer
		for _, l := range s.lines {
			if l.waiting.Len() == 0 || l.fullLocked() != nil {
				continue
			}
			if n := l.waiting.Front().Value.(*newcomer); first == nil || n.came < first.came {
				longest, first = l, n
			}
		}
		if first == nil {
			return
		}
		longest.waiting.Remove(longest.waiting.Front())
		longest.letInLocked(first.journey)
		close(first.turn)
	}
}

func (s *PlaceSet) lineLocked(own, next *Places) *line {
	for _, l := range s.lines {
		if l.own == own && l.next == next {
			return l
		}
	}
	l := &line{own: own, next: next}
	s.lines = append(s.lines, l)
	return l
}

func (p *Places) take(j *journey) {
	p.set.mu.Lock()
	defer p.set.mu.Unlock()
	p.taken++
	if j != nil && j.to == p {
		j.endLocked()
	}
}

func (p *Places) await(j *journey, started, ended <-chan struct{}) (got, stood bool) {
	s := p.set
	s.mu.Lock()
	l := s.lineLocked(p, j.nextLocked(p))
	if l.fullLocked() == nil {
		l.letInLocked(j)
		s.mu.Unlock()
		return true, false
	}
	s.came++
	n := &newcomer{came: s.came, journey: j, turn: make(chan struct{})}
	standing := l.waiting.PushBack(n)
	s.mu.Unlock()
	select {
	case <-n.turn:
		return true, true
	case <-started:
		got = true
	case <-ended:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-n.turn:
		if !got {
			p.taken--
			j.endLocked()
			s.letInLocked()
		}
	default:
		l.waiting.Remove(standing)
		if got {
			p.taken++
		}
	}
	return got, true
}

func (p *Places) giveUp(j *journey) {
	p.set.mu.Lock()
	defer p.set.mu.Unlock()
	p.taken--
	j.endLocked()
	p.set.letInLocked()
}

const journeyLimit = 100 * time.Millisecond

type journey struct {
	ctx      context.Context
	to       *Places
	underway bool
	late     *time.Timer
	stay     func() bool
}

type journeyKey struct{}

// GoesOnTo is ctx for a request that gets its first connection at another pool and then needs one of
// the pool whose places next is: a new request is let in only while next has room too, so that it does
// not start and then wait there. Once it is let in, next has one place less for other new requests until
// it comes there, its request ends or 100 ms have passed, so a request that first does something
// longer holds nobody back. It is ctx itself where ctx says so already.
func GoesOnTo(ctx context.Context, next *Places) context.Context {
	if j := journeyOf(ctx); j != nil && j.to == next {
		return ctx
	}
	return context.WithValue(ctx, journeyKey{}, &journey{ctx: ctx, to: next})
}

func journeyOf(ctx context.Context) *journey {
	j, _ := ctx.Value(journeyKey{}).(*journey)
	return j
}

func (j *journey) nextLocked(from *Places) *Places {
	if j == nil || j.underway || j.to == from || j.to.set != from.set {
		return nil
	}
	return j.to
}

func (j *journey) setOffLocked() {
	if j.underway {
		return
	}
	j.underway = true
	j.to.expected++
	j.late = time.AfterFunc(journeyLimit, j.end)
	j.stay = context.AfterFunc(j.ctx, j.end)
}

func (j *journey) end() {
	j.to.set.mu.Lock()
	defer j.to.set.mu.Unlock()
	j.endLocked()
}

func (j *journey) endLocked() {
	if j == nil || !j.underway {
		return
	}
	j.underway = false
	j.to.expected--
	j.late.Stop()
	j.stay()
	j.to.set.letInLocked()
}
