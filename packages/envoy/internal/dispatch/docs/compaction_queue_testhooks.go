//go:build testhooks

package docs

import "context"

// pauseState is what Quiesce holds the compaction queue with (hold): paused is set while Quiesce
// runs, and holds off every note and every step until it returns; idle is closed once the step in
// flight has ended, nil while none is. The queue's lock (compactionQueue.mu) guards both.
type pauseState struct {
	paused bool
	idle   chan struct{}
}

// held reports whether Quiesce holds the queue.
func (p *pauseState) held() bool {
	return p.paused
}

// stepStarted marks a step in flight, which stepEnded ends.
func (p *pauseState) stepStarted() {
	p.idle = make(chan struct{})
}

// stepEnded tells a Quiesce waiting for the step in flight that it has ended.
func (p *pauseState) stepEnded() {
	close(p.idle)
	p.idle = nil
}

// hold holds the queue for Quiesce: it takes no note and starts no step, waits within ctx for the
// step in flight to end, and drops what the queue holds. The returned resume takes notes again.
func (q *compactionQueue) hold(ctx context.Context) (resume func()) {
	q.mu.Lock()
	q.pause.paused = true
	idle := q.pause.idle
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
		q.pause.paused = false
		q.mu.Unlock()
		q.signal()
	}
}
