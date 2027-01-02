package programcalls

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const sharedServes = 10 * time.Second

// shared is a read whose answer serves every request for ten seconds. Requests that come while it is under
// way wait for that one. Nobody may change what it gives.
type shared[T any] struct {
	clock clock.Clock
	bound func() (context.Context, context.CancelFunc)
	read  func(context.Context) (T, error)

	mu      sync.Mutex
	kept    *sharedRead[T]
	reading *sharedRead[T]
	began   time.Time
}

type sharedRead[T any] struct {
	asked time.Time
	done  chan struct{}
	value T
	err   error
}

func newShared[T any](ctx context.Context, clk clock.Clock, wait time.Duration, read func(context.Context) (T, error)) *shared[T] {
	return &shared[T]{clock: clk, read: read, bound: func() (context.Context, context.CancelFunc) {
		return clock.WithShownTimeout(clk, ctx, wait)
	}}
}

func (s *shared[T]) get(ctx context.Context) (T, error) {
	s.mu.Lock()
	read := s.kept
	if read == nil || s.clock.Now().Sub(read.asked) >= sharedServes {
		if s.reading == nil {
			s.begin()
		}
		read = s.reading
	}
	s.mu.Unlock()
	select {
	case <-read.done:
		return read.value, read.err
	case <-ctx.Done():
		var none T
		return none, context.Cause(ctx)
	}
}

// newest is the last value that was read, however old. It waits for no read, and starts one at most every
// ten seconds.
func (s *shared[T]) newest() T {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reading == nil && s.clock.Now().Sub(s.began) >= sharedServes {
		s.begin()
	}
	if s.kept == nil {
		var none T
		return none
	}
	return s.kept.value
}

func (s *shared[T]) begin() {
	read := &sharedRead[T]{asked: s.clock.Now(), done: make(chan struct{})}
	s.reading, s.began = read, read.asked
	go s.run(read)
}

func (s *shared[T]) run(read *sharedRead[T]) {
	ctx, cancel := s.bound()
	defer cancel()
	read.value, read.err = s.read(ctx)
	s.mu.Lock()
	s.reading = nil
	if read.err == nil {
		s.kept = read
	}
	s.mu.Unlock()
	close(read.done)
}
