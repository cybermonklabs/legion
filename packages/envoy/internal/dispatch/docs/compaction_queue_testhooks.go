//go:build testhooks

package docs

import "context"

type pauseState struct {
	paused bool
	idle   chan struct{}
}

func (p *pauseState) held() bool {
	return p.paused
}

func (p *pauseState) stepStarted() {
	p.idle = make(chan struct{})
}

func (p *pauseState) stepEnded() {
	close(p.idle)
	p.idle = nil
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
