package delivery

import (
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

type keyedRunner[T any] struct {
	handle func(T)

	mu     sync.Mutex
	queued map[string][]T
	drains duty.Work
}

func newKeyedRunner[T any](handle func(T)) *keyedRunner[T] {
	return &keyedRunner[T]{handle: handle, queued: map[string][]T{}}
}

func (r *keyedRunner[T]) run(key string, item T) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drains.Stopped() {
		return false
	}
	if waiting, active := r.queued[key]; active {
		r.queued[key] = append(waiting, item)
		return true
	}
	r.queued[key] = nil
	r.drains.Go(func() { r.drain(key, item) })
	return true
}

func (r *keyedRunner[T]) drain(key string, item T) {
	for {
		r.handle(item)
		r.mu.Lock()
		waiting := r.queued[key]
		if len(waiting) == 0 {
			delete(r.queued, key)
			r.mu.Unlock()
			return
		}
		item = waiting[0]
		var zero T
		waiting[0] = zero
		r.queued[key] = waiting[1:]
		r.mu.Unlock()
	}
}

func (r *keyedRunner[T]) stop() []T {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drains.Stop()
	var waiting []T
	for key, items := range r.queued {
		waiting = append(waiting, items...)
		r.queued[key] = nil
	}
	return waiting
}

func (r *keyedRunner[T]) wait() {
	r.drains.Wait()
}
