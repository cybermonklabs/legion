package runner

import (
	"container/list"
	"context"
	"sync"
)

// slots is the one --jobs pool that every checker of a model draws from, whichever stage starts
// it: a TLC run takes its workers, any other checker one slot. Waiters are served in arrival
// order, so a TLC run waiting for its workers is not overtaken by smaller checkers.
type slots struct {
	mu      sync.Mutex
	size    int
	used    int
	waiters list.List // of *slotWaiter
}

type slotWaiter struct {
	n     int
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
	s.mu.Lock()
	if s.size-s.used >= n && s.waiters.Len() == 0 {
		s.used += n
		s.mu.Unlock()
		return nil
	}
	w := &slotWaiter{n: n, ready: make(chan struct{})}
	elem := s.waiters.PushBack(w)
	s.mu.Unlock()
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

// grant serves waiters in order while the first one fits.
func (s *slots) grant() {
	for e := s.waiters.Front(); e != nil; e = s.waiters.Front() {
		w := e.Value.(*slotWaiter)
		if s.size-s.used < w.n {
			return
		}
		s.used += w.n
		s.waiters.Remove(e)
		close(w.ready)
	}
}
