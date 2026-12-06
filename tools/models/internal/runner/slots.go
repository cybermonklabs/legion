package runner

import (
	"container/list"
	"context"
	"sync"
)

// slots is the one --jobs pool that every checker of a model draws from, whichever stage starts
// it: a TLC run takes its workers, any other checker one slot. Waiters are served in arrival
// order, so a TLC run waiting for its workers is not overtaken by smaller checkers, with one
// exception where the pool has more than one slot: a transpile that has not started lets each TLC
// run waiting behind it go first (next).
type slots struct {
	mu      sync.Mutex
	size    int
	used    int
	waiters list.List
}

// slotKind is what a request is for: a transpile, a TLC run, or any other checker.
type slotKind int

const (
	slotOther slotKind = iota
	slotTranspile
	slotTLC
)

type slotWaiter struct {
	n     int
	kind  slotKind
	ready chan struct{}
}

func newSlots(jobs int) *slots {
	return &slots{size: max(1, jobs)}
}

// weight is what a checker that wants n slots takes: a TLC run with more workers than --jobs
// still runs, alone.
func (s *slots) weight(n int) int {
	return min(max(1, n), s.size)
}

func (s *slots) acquire(ctx context.Context, n int) error {
	return s.request(ctx, n, slotOther, nil)
}

// request waits for n slots for a checker of kind. queued, where set, runs once the request is in
// line, or granted: a check that goes on from one checker to its next frees there the slots it
// held, so they serve this request, or one that the order puts ahead of it, before any later one.
func (s *slots) request(ctx context.Context, n int, kind slotKind, queued func()) error {
	s.mu.Lock()
	if s.size-s.used >= n && s.waiters.Len() == 0 {
		s.used += n
		s.mu.Unlock()
		if queued != nil {
			queued()
		}
		return nil
	}
	w := &slotWaiter{n: n, kind: kind, ready: make(chan struct{})}
	elem := s.waiters.PushBack(w)
	s.mu.Unlock()
	if queued != nil {
		queued()
	}
	select {
	case <-w.ready:
		return nil
	case <-ctx.Done():
		s.mu.Lock()
		select {
		case <-w.ready: // Granted while the context ended: give the slots back.
			s.used -= n
		default:
			s.waiters.Remove(elem)
		}
		s.grant()
		s.mu.Unlock()
		return ctx.Err()
	}
}

func (s *slots) release(n int) {
	s.mu.Lock()
	s.used -= n
	s.grant()
	s.mu.Unlock()
}

// grant serves waiters while the next one fits.
func (s *slots) grant() {
	for e := s.next(); e != nil; e = s.next() {
		w := e.Value.(*slotWaiter)
		if s.size-s.used < w.n {
			return
		}
		s.used += w.n
		s.waiters.Remove(e)
		close(w.ready)
	}
}

// next is the waiter served next: the first in arrival order, except that, in a pool of more than
// one slot, a transpile that has not started lets each TLC run waiting behind it go first. That
// run's transpile has ended, so it checks at once, where a transpile only readies checks. Every
// other checker keeps its place, so a checker that asks after an Apalache check, which asks for
// every slot, still waits behind it. With one slot nothing runs beside anything, and any order
// takes the same time, so the order stays arrival order.
func (s *slots) next() *list.Element {
	var tlc bool // A TLC run waits in line.
	if s.size > 1 {
		for e := s.waiters.Back(); e != nil && !tlc; e = e.Prev() {
			tlc = e.Value.(*slotWaiter).kind == slotTLC
		}
	}
	for e := s.waiters.Front(); e != nil; e = e.Next() {
		// A transpile met here waits before the last TLC run in line, which ends the walk.
		if !tlc || e.Value.(*slotWaiter).kind != slotTranspile {
			return e
		}
	}
	return nil
}
