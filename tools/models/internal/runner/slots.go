package runner

import (
	"container/list"
	"context"
	"sync"
)

// slots is the one --jobs pool that every checker of a model draws from, whichever stage starts
// it: a TLC run takes its workers, any other checker one slot. When only one JVM fits, a Java
// waiter does not block eligible non-Java waiters while a Java process is active.
type slots struct {
	mu      sync.Mutex
	size    int
	used    int
	java    bool
	waiters list.List
}

type slotWaiter struct {
	n     int
	java  bool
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

func (s *slots) acquire(ctx context.Context, n int, java bool) error {
	s.mu.Lock()
	if s.size-s.used >= n && (!java || !s.java) && s.waiters.Len() == 0 {
		s.used += n
		s.java = s.java || java
		s.mu.Unlock()
		return nil
	}
	w := &slotWaiter{n: n, java: java, ready: make(chan struct{})}
	elem := s.waiters.PushBack(w)
	s.grant()
	s.mu.Unlock()
	select {
	case <-w.ready:
		return nil
	case <-ctx.Done():
		s.mu.Lock()
		select {
		case <-w.ready: // Granted while the context ended: give the slots back.
			s.used -= n
			if java {
				s.java = false
			}
		default:
			s.waiters.Remove(elem)
		}
		s.grant()
		s.mu.Unlock()
		return ctx.Err()
	}
}

func (s *slots) release(n int, java bool) {
	s.mu.Lock()
	s.used -= n
	if java {
		s.java = false
	}
	s.grant()
	s.mu.Unlock()
}

// grant preserves CPU queue order among waiters that can run with the current Java process.
func (s *slots) grant() {
	for e := s.waiters.Front(); e != nil; {
		next := e.Next()
		w := e.Value.(*slotWaiter)
		if w.java && s.java {
			e = next
			continue
		}
		if s.size-s.used < w.n {
			return
		}
		s.used += w.n
		s.java = s.java || w.java
		s.waiters.Remove(e)
		close(w.ready)
		e = next
	}
}
