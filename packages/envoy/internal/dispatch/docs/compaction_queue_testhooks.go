//go:build testhooks

package docs

import (
	"context"
	"time"
)

type pauseState struct {
	paused    bool
	idle      chan struct{}
	afterStep func(room string, retry time.Duration, next compactionNext)
}

func (p *pauseState) held() bool {
	return p.paused
}

func (p *pauseState) stepStarted() {
	p.idle = make(chan struct{})
}

func (p *pauseState) stepReturned(room string, retry time.Duration, next compactionNext) {
	if p.afterStep != nil {
		p.afterStep(room, retry, next)
	}
}

func (p *pauseState) stepEnded() {
	close(p.idle)
	p.idle = nil
}

// SchedulesCompaction reports whether this service's compaction queue runs: it does unless
// ShutCompactionQueueForTest shut it or the service has shut down.
func (s *Service) SchedulesCompaction() bool {
	q := s.compactions
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.shut
}

func (q *compactionQueue) pause(ctx context.Context) (resume func()) {
	q.mu.Lock()
	q.paused = true
	idle := q.idle
	q.mu.Unlock()
	if idle != nil {
		select {
		case <-idle:
		case <-ctx.Done():
		}
	}
	q.mu.Lock()
	q.dropQueuedLocked()
	q.mu.Unlock()
	return func() {
		q.mu.Lock()
		q.paused = false
		q.mu.Unlock()
		q.signal()
	}
}
