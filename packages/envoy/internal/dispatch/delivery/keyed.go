package delivery

import (
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// keyedRunner runs handle on items one key at a time and on different keys at once: items of one
// key run in the order run was given them, each after the one before it has returned, and an item
// of another key does not wait for them. A key has a goroutine only while it has an item in its
// handler; the goroutine takes the items that queued behind it and exits once its queue is empty,
// so an idle key costs nothing.
//
// The intake runs a message per key this way (Intake.subscribe): two messages about one pull
// request or one run each fetch that thing's current state from GitHub and write it, and run at
// once an older fetch could be written after a newer one.
type keyedRunner[T any] struct {
	handle func(T)

	mu sync.Mutex
	// queued holds a key for each key with a goroutine, mapped to the items waiting behind the one
	// in its handler, oldest first.
	queued map[string][]T
	// drains counts each key's goroutine (drain) while it runs, and refuses every item once stop
	// has stopped it: run reads Stopped and stop calls Stop under mu, so an item queued behind a
	// running key is refused as an item that would start a drain is.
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
	// Stop runs under mu, which this holds, so a runner the check above found not stopped admits
	// the drain.
	r.drains.Begin(1)
	go r.drain(key, item)
	return true
}

func (r *keyedRunner[T]) drain(key string, item T) {
	defer r.drains.Done()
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
