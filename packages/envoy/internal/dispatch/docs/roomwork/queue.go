// Package roomwork runs the work a process owes its document rooms, with one entry for each key
// however often the key is put, and a limit on the keys it holds.
package roomwork

import (
	"context"
	"sync"
)

const workers = 8

// Queue holds at most its limit of keys, waiting and running together. A key never runs twice at
// once, so a room that waits holds one worker and no other room's work.
type Queue[K comparable, W any] struct {
	merge   func(waiting, next W) W
	perform func(ctx context.Context, key K, work W)
	ready   chan K

	mu      sync.Mutex
	entries map[K]*entry[W]
}

type entry[W any] struct {
	work    W
	waiting bool
	running bool
}

// New makes a queue of at most limit keys. merge joins the work that waits for a key with the next
// work put for it.
func New[K comparable, W any](limit int, merge func(waiting, next W) W, perform func(ctx context.Context, key K, work W)) *Queue[K, W] {
	return &Queue[K, W]{merge: merge, perform: perform, ready: make(chan K, limit), entries: map[K]*entry[W]{}}
}

// Put never blocks. It reports false, and keeps nothing, for a new key past the limit.
func (q *Queue[K, W]) Put(key K, work W) (kept bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	held := q.entries[key]
	if held == nil {
		if len(q.entries) == cap(q.ready) {
			return false
		}
		held = &entry[W]{}
		q.entries[key] = held
	}
	if held.waiting {
		held.work = q.merge(held.work, work)
		return true
	}
	held.work, held.waiting = work, true
	if !held.running {
		q.ready <- key
	}
	return true
}

// Run performs the work until ctx has ended, and returns once every worker has.
func (q *Queue[K, W]) Run(ctx context.Context) {
	var running sync.WaitGroup
	for range workers {
		running.Add(1)
		go func() {
			defer running.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case key := <-q.ready:
					q.run(ctx, key)
				}
			}
		}()
	}
	running.Wait()
}

func (q *Queue[K, W]) run(ctx context.Context, key K) {
	q.mu.Lock()
	held := q.entries[key]
	work := held.work
	*held = entry[W]{running: true}
	q.mu.Unlock()
	q.perform(ctx, key, work)
	q.mu.Lock()
	defer q.mu.Unlock()
	held.running = false
	if held.waiting {
		q.ready <- key
		return
	}
	delete(q.entries, key)
}
