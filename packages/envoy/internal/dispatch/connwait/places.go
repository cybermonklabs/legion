package connwait

import (
	"container/list"
	"sync"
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
	size int

	mu    sync.Mutex
	taken int
	line  list.List
}

// PlaceCounts is the places of one pool: how many are taken, how many new requests wait in line for
// one, and up to how many taken ones a new request gets one.
type PlaceCounts struct {
	Taken, Waiting, Size int
}

// NewPlaces is the places of a pool that lets a new request in while fewer than size are taken.
func NewPlaces(size int) *Places { return &Places{size: max(size, 1)} }

// Counts is the places as they are now.
func (p *Places) Counts() PlaceCounts {
	p.mu.Lock()
	defer p.mu.Unlock()
	return PlaceCounts{Taken: p.taken, Waiting: p.line.Len(), Size: p.size}
}

// GiveBack gives back the place that Wait.End handed over with a connection.
func (p *Places) GiveBack() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.giveBackLocked()
}

func (p *Places) giveBackLocked() {
	p.taken--
	for p.taken < p.size && p.line.Len() > 0 {
		p.taken++
		close(p.line.Remove(p.line.Front()).(chan struct{}))
	}
}

func (p *Places) take() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.taken++
}

func (p *Places) hasRoom() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.taken < p.size
}

func (p *Places) takeIfFreeLocked() bool {
	if p.taken >= p.size {
		return false
	}
	p.taken++
	return true
}

func (p *Places) await(started, ended <-chan struct{}) (got, stood bool) {
	p.mu.Lock()
	if p.takeIfFreeLocked() {
		p.mu.Unlock()
		return true, false
	}
	turn := make(chan struct{})
	standing := p.line.PushBack(turn)
	p.mu.Unlock()
	select {
	case <-turn:
		return true, true
	case <-started:
		got = true
	case <-ended:
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-turn:
		if !got {
			p.giveBackLocked()
		}
	default:
		p.line.Remove(standing)
		if got {
			p.taken++
		}
	}
	return got, true
}
